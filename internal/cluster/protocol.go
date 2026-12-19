// Package cluster connects the scheduler to outbound agents. Only small,
// versioned control messages use the socket; archives travel over HTTP.
package cluster

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"nebula/internal/engine"
	"nebula/internal/release"
	"nebula/internal/resource"
	"nebula/internal/scheduler"
)

// The v5 registration envelope lets a previous coordinator ignore Build.
// v6 adds negotiation, health and optional extension and binding pins, retaining v5
// fencing and live adoption.
const protocol = 5
const (
	agentHeader   = "X-Nebula-Agent"
	attemptHeader = "X-Nebula-Attempt"
	heartbeat     = 5 * time.Second
	lease         = 30 * time.Second
	maxFrame      = 8 << 20
)

// Neither the archive attempt header nor a reconnect's session and active
// tokens may be forwarded to a redirect target.
var agentClient = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}}

type frame struct {
	Epoch       int64              `json:"epoch,omitempty"`
	Pool        string             `json:"pool,omitempty"`
	Tokens      []string           `json:"tokens,omitempty"`
	Resume      bool               `json:"resume,omitempty"`
	Type        string             `json:"type"`
	Version     int                `json:"version,omitempty"`
	Build       *release.Manifest  `json:"build,omitempty"`
	Health      *agentHealth       `json:"health,omitempty"`
	Agent       *scheduler.Agent   `json:"agent,omitempty"`
	Session     string             `json:"session,omitempty"`
	Token       string             `json:"token,omitempty"`
	TraceParent string             `json:"traceparent,omitempty"`
	Run         string             `json:"run,omitempty"`
	Invocation  engine.ID          `json:"invocation,omitempty"`
	Scope       engine.ID          `json:"scope,omitempty"`
	Handler     string             `json:"handler,omitempty"`
	Input       json.RawMessage    `json:"input,omitempty"`
	Options     *scheduler.Options `json:"options,omitempty"`
	TimeoutUs   int64              `json:"timeoutUs,omitempty"` // remaining attempt budget on start
	TimedOut    bool               `json:"timedOut,omitempty"`  // cancellation reason
	Stream      string             `json:"stream,omitempty"`
	Text        string             `json:"text,omitempty"`
	Outcome     *outcome           `json:"outcome,omitempty"`
	Reports     reportBatch        `json:"reports,omitempty"`
	Error       string             `json:"error,omitempty"`

	// A v6-capable registration advertises bundles. Offers carry only
	// the digest of the one bundle authorized for the handler.
	Extensions      extensionList `json:"extensions,omitempty"`
	ExtensionDigest string        `json:"extensionDigest,omitempty"`
	// All effective grants on welcome, only the requested pins on offer.
	BindingPins bindingList `json:"bindingPins,omitempty"`
}

// Reject an unsendable start before the engine durably authorizes it. Reserve
// room for the token, traceparent and framing. JSON escaping grows a byte by
// at most 6x, so only unusually large inputs need a preflight encoding.
func fitsStart(input json.RawMessage) bool {
	const limit = maxFrame - 512
	if len(input) <= limit/6 {
		return true
	}
	if len(input) > maxFrame {
		return false
	}
	b, err := json.Marshal(input)
	return err == nil && len(b) <= limit
}

type outcome struct {
	CacheBypass string          `json:"cacheBypass,omitempty"`
	Usage       *resource.Usage `json:"usage,omitempty"`
	Lost        bool            `json:"lost,omitempty"`
	Output      json.RawMessage `json:"output,omitempty"`
	Error       string          `json:"error,omitempty"`
	Code        *int            `json:"code,omitempty"`
	Invalid     bool            `json:"invalid,omitempty"`
	Canceled    bool            `json:"canceled,omitempty"`
	TimedOut    bool            `json:"timedOut,omitempty"` // also Canceled for older coordinators

	InvalidResult bool `json:"invalidResult,omitempty"` // pinned extensions and bound exec
}

// Only an explicit negative response to a start or probe confirms loss. An
// empty or contradictory completion is a protocol failure, never a lost job.
func (m frame) completion() outcome {
	if m.Type == "lost" && m.Outcome == nil && m.Error == "" {
		return outcome{Lost: true}
	}
	if m.Type != "completed" || m.Outcome == nil || m.Outcome.Lost || m.Error != "" {
		return outcome{}
	}
	return *m.Outcome
}

func token() string {
	var b [20]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func Loopback(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return host == "localhost" || net.ParseIP(strings.Trim(host, "[]")).IsLoopback()
}

func Endpoint(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Scheme != "https" && !(u.Scheme == "http" && Loopback(u.Host)) {
		return "", errors.New("expected HTTPS coordinator address (HTTP allowed on loopback)")
	}
	return strings.TrimSuffix(u.String(), "/"), nil
}

type link struct {
	ctx     context.Context
	stop    context.CancelFunc
	ws      *websocket.Conn
	control chan frame
	logs    chan frame
	reports chan []report
	epoch   int64
	current func() bool
	health  atomic.Pointer[healthMonitor] // set only after v6 registration
}

func connect(ctx context.Context, ws *websocket.Conn, epoch int64, current func() bool) *link {
	ctx, stop := context.WithCancel(ctx)
	ws.SetReadLimit(maxFrame)
	l := &link{
		ctx: ctx, stop: stop, ws: ws, epoch: epoch, current: current,
		control: make(chan frame, 128), logs: make(chan frame, 64),
		reports: make(chan []report),
	}
	go l.writeLoop()
	return l
}

func (l *link) send(m frame) bool {
	if l.current != nil && !l.current() {
		l.stop()
		return false
	}
	select {
	case <-l.ctx.Done():
		return false
	case l.control <- m:
		return true
	default:
		l.stop()
		return false // a wedged peer must reconnect and reconcile
	}
}

func (l *link) writeLoop() {
	defer l.stop()
	defer l.ws.CloseNow()
	tick := time.NewTicker(heartbeat)
	defer tick.Stop()
	// wsjson encodes synchronously. Reuse one frame instead of boxing a
	// fresh copy for every message, and release payloads before waiting.
	var m frame
	for {
		m = frame{}
		select {
		case <-l.ctx.Done():
			return
		case m = <-l.control:
		default:
			select {
			case <-l.ctx.Done():
				return
			case m = <-l.control:
			case m = <-l.logs:
			case m.Reports = <-l.reports:
				m.Type = "heartbeat"
			case <-tick.C:
				m.Type = "heartbeat"
			}
		}
		// Recheck after dequeue, including idle heartbeats. In particular,
		// shutdown of a fenced owner must not cancel an adoptable command.
		if l.current != nil && !l.current() {
			return
		}
		if l.epoch != 0 {
			m.Epoch = l.epoch
		}
		if m.Type == "heartbeat" {
			if health := l.health.Load(); health != nil {
				h := health.report()
				m.Health = &h
			}
		}
		ctx, cancel := context.WithTimeout(l.ctx, heartbeat)
		err := wsjson.Write(ctx, l.ws, &m)
		cancel()
		if err != nil {
			return
		}
	}
}

func (l *link) read() (frame, error) {
	var m frame
	err := l.readInto(&m)
	return m, err
}

func (l *link) readInto(v any) error {
	ctx, cancel := context.WithTimeout(l.ctx, 3*heartbeat)
	defer cancel()
	return wsjson.Read(ctx, l.ws, v)
}

func invalidFrame(err error) bool {
	var syntax *json.SyntaxError
	var field *json.UnmarshalTypeError
	switch websocket.CloseStatus(err) {
	case websocket.StatusProtocolError, websocket.StatusInvalidFramePayloadData, websocket.StatusMessageTooBig:
		return true
	}
	return errors.As(err, &syntax) || errors.As(err, &field) || errors.Is(err, websocket.ErrMessageTooBig) ||
		errors.Is(err, errExtensions) || errors.Is(err, errBindings)
}
