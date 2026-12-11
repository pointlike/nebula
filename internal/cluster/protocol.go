// Package cluster connects the scheduler to outbound agents. Only small,
// versioned control messages use the socket; archives travel over HTTP.
package cluster

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"nebula/internal/artifact"
	"nebula/internal/engine"
	"nebula/internal/resource"
	"nebula/internal/scheduler"
)

// v3 requires environment-aware offers. Earlier agents would silently
// ignore a container pin and run the command on the host.
const protocol = 3
const (
	heartbeat = 5 * time.Second
	lease     = 30 * time.Second
	maxFrame  = 8 << 20
)

type frame struct {
	Pool        string             `json:"pool,omitempty"`
	Tokens      []string           `json:"tokens,omitempty"`
	Resume      bool               `json:"resume,omitempty"`
	Type        string             `json:"type"`
	Version     int                `json:"version,omitempty"`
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
	Stream      string             `json:"stream,omitempty"`
	Text        string             `json:"text,omitempty"`
	Outcome     *outcome           `json:"outcome,omitempty"`
	Reports     reportBatch        `json:"reports,omitempty"`
	Error       string             `json:"error,omitempty"`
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
}

func connect(ctx context.Context, ws *websocket.Conn) *link {
	ctx, stop := context.WithCancel(ctx)
	ws.SetReadLimit(maxFrame)
	l := &link{
		ctx: ctx, stop: stop, ws: ws,
		control: make(chan frame, 128), logs: make(chan frame, 64),
		reports: make(chan []report),
	}
	go l.writeLoop()
	return l
}

func (l *link) send(m frame) bool {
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
	for {
		var m frame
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
				// Optional heartbeat data is ignored by older coordinators.
				m.Type = "heartbeat"
			case <-tick.C:
				m.Type = "heartbeat"
			}
		}
		ctx, cancel := context.WithTimeout(l.ctx, heartbeat)
		err := wsjson.Write(ctx, l.ws, m)
		cancel()
		if err != nil {
			return
		}
	}
}

func (l *link) read() (frame, error) {
	ctx, cancel := context.WithTimeout(l.ctx, 3*heartbeat)
	defer cancel()
	var m frame
	err := wsjson.Read(ctx, l.ws, &m)
	return m, err
}

func invalidFrame(err error) bool {
	var syntax *json.SyntaxError
	var field *json.UnmarshalTypeError
	switch websocket.CloseStatus(err) {
	case websocket.StatusProtocolError, websocket.StatusInvalidFramePayloadData, websocket.StatusMessageTooBig:
		return true
	}
	return errors.As(err, &syntax) || errors.As(err, &field) || errors.Is(err, websocket.ErrMessageTooBig)
}

func Archives(store *artifact.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		digest := r.PathValue("digest")
		switch r.Method {
		case "GET":
			f, err := store.Archive(digest)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			defer f.Close()
			w.Header().Set("Content-Type", "application/octet-stream")
			io.Copy(w, f)
		case "PUT":
			ref := artifact.Ref{Kind: "tree", Digest: digest, Size: r.ContentLength}
			if err := store.Receive(r.Context(), ref, r.Body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "GET or PUT required", http.StatusMethodNotAllowed)
		}
	}
}

func (a *Agent) transfer(ctx context.Context, ref artifact.Ref, upload bool) error {
	var body io.Reader
	method := "GET"
	if upload {
		f, err := a.Store.Archive(ref.Digest)
		if err != nil {
			return err
		}
		defer f.Close()
		body, method = f, "PUT"
	} else if a.Store.Verify(ctx, ref) == nil {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, method, a.Server+"/api/artifacts/"+url.PathEscape(ref.Digest), body)
	if err != nil {
		return err
	}
	if upload {
		req.ContentLength = ref.Size
	}
	req.Header.Set("Authorization", "Bearer "+a.Key)
	req.Header.Set("X-Nebula-Agent", a.Info.ID)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("artifact %s: %s", method, resp.Status)
	}
	if upload {
		return nil
	}
	return a.Store.Receive(ctx, ref, resp.Body)
}

func InputDigest(handler string, input json.RawMessage) string {
	if handler != "exec" && !strings.HasPrefix(handler, "workspace.") {
		return ""
	}
	var build struct{ Input artifact.Ref }
	if json.Unmarshal(input, &build) != nil {
		return ""
	}
	return build.Input.Digest
}
