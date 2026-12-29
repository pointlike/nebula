// Package otlp is an optional, bounded OTLP/HTTP JSON writer. No network
// operation, encoding or retry runs on a producer's goroutine.
package otlp

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"nebula/internal/telemetry"
)

type Exporter struct {
	base     string
	client   *http.Client
	interval time.Duration
	start    time.Time
	instance string
	records  chan Span
	snapshot func() telemetry.Snapshot
	drop     func(uint64)
}

// Span is a completed active segment or physical attempt. Never enqueue
// engine.Event: inputs, results, errors and private checkpoints stay local.
type Span struct {
	Operation, EventID string // source intake or trigger evaluation
	Run, Status, Agent string
	Start, End         int64 // Unix microseconds
	RunStart           int64
	Segment            int
	Invocation         int
	Attempt            int
	Link               string // optional inbound W3C traceparent
}

// Validate checks the deployment settings without starting an exporter.
func Validate(base string, interval time.Duration) error {
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		(u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback()))) {
		return errors.New("expected an HTTPS OTLP base URL (HTTP allowed on loopback)")
	}
	if interval < time.Second || interval > time.Hour {
		return errors.New("OTLP interval must be between 1s and 1h")
	}
	return nil
}

func New(base string, interval time.Duration, snapshot func() telemetry.Snapshot, drop func(uint64)) (*Exporter, error) {
	if err := Validate(base, interval); err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	return &Exporter{
		base: strings.TrimRight(base, "/"), interval: interval, client: client, snapshot: snapshot, drop: drop,
		start: time.Now(), instance: rand.Text(), records: make(chan Span, 2048),
	}, nil
}

func (e *Exporter) Record(s Span) {
	select {
	case e.records <- s:
	default:
		e.drop(1)
	}
}

func (e *Exporter) Run(ctx context.Context) {
	metrics := time.NewTicker(e.interval)
	batch := time.NewTicker(time.Second)
	defer metrics.Stop()
	defer batch.Stop()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case now := <-metrics.C:
			e.post(ctx, "metrics", encodeMetrics(e.snapshot(), e.start, now), 1)
		case <-batch.C:
			for n := len(e.records); n > 0 && ctx.Err() == nil; n -= 256 {
				var spans, logs []object
				for range min(n, 256) {
					span, log := encodeSpan(<-e.records)
					spans = append(spans, span)
					if log != nil {
						logs = append(logs, log)
					}
				}
				e.post(ctx, "traces", spans, len(spans))
				if len(logs) > 0 {
					e.post(ctx, "logs", logs, len(logs))
				}
			}
		}
	}
}

type object map[string]any

func attr(name, value string) object {
	return object{"key": name, "value": object{"stringValue": value}}
}

func (e *Exporter) post(ctx context.Context, signal string, data any, count int) {
	field, suffix := "metrics", "Metrics"
	switch signal {
	case "logs":
		field, suffix = "logRecords", "Logs"
	case "traces":
		field, suffix = "spans", "Spans"
	}
	resource := object{"attributes": []object{attr("service.name", "nebula"), attr("service.instance.id", e.instance)}}
	body, err := json.Marshal(object{"resource" + suffix: []object{{
		"resource": resource, "scope" + suffix: []object{{"scope": object{"name": "nebula"}, field: data}},
	}}})
	if err != nil || !e.send(ctx, signal, body) {
		e.drop(uint64(count))
	}
}

func (e *Exporter) send(ctx context.Context, signal string, body []byte) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.base+"/v1/"+signal, bytes.NewReader(body))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := e.client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	reply, err := io.ReadAll(io.LimitReader(resp.Body, 4097))
	if err != nil || len(reply) > 4096 || resp.StatusCode != 200 {
		return false
	}
	// A partial success is not retryable. Count it as a failed batch.
	var ack struct{ PartialSuccess map[string]any }
	return len(reply) == 0 || json.Unmarshal(reply, &ack) == nil && len(ack.PartialSuccess) == 0
}

func hashID(s string, size int) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:size])
}

// EventParent derives the same parent from the durable receipt/delivery ID
// after restart, without storing trace data or upstream headers in SQLite.
func EventParent(operation, id string) string {
	key := operation + ":" + id
	return "00-" + hashID(key, 16) + "-" + hashID(key, 8) + "-01"
}

func attemptID(key string, invocation, attempt int) string {
	return hashID(key+":attempt:"+strconv.Itoa(invocation)+":"+strconv.Itoa(attempt), 8)
}

func AttemptParent(run string, started int64, invocation, attempt int) string {
	key := strconv.FormatInt(started, 10) + ":" + run
	return "00-" + hashID(key, 16) + "-" + attemptID(key, invocation, attempt) + "-01"
}

func encodeSpan(s Span) (object, object) {
	// Deterministic identity across process restarts without keeping a span
	// alive during a durable sleep. Each segment has its own root span.
	key := strconv.FormatInt(s.RunStart, 10) + ":" + s.Run
	trace := hashID(key, 16)
	id := hashID(key+":"+strconv.Itoa(s.Segment), 8)
	start := strconv.FormatInt(s.Start*1000, 10)
	end := strconv.FormatInt(max(s.Start, s.End)*1000, 10)
	attrs := []object{attr("nebula.run.id", s.Run), attr("nebula.status", s.Status)}
	span := object{"name": "nebula.run", "traceId": trace, "kind": 1,
		"startTimeUnixNano": start, "endTimeUnixNano": end}
	if s.Invocation > 0 {
		span["name"], span["parentSpanId"] = "nebula.attempt", id
		inv, num := strconv.Itoa(s.Invocation), strconv.Itoa(s.Attempt)
		id = attemptID(key, s.Invocation, s.Attempt)
		attrs = append(attrs, attr("nebula.invocation", inv), attr("nebula.attempt", num), attr("nebula.agent", s.Agent))
	} else if s.Operation != "" {
		parent := EventParent(s.Operation, s.EventID)
		span["name"], span["traceId"], id = s.Operation, parent[3:35], parent[36:52]
		attrs = attrs[1:] // no pipeline run identity at intake
	}
	if s.Invocation == 0 && validParent(s.Link) {
		span["links"] = []object{{"traceId": s.Link[3:35], "spanId": s.Link[36:52]}}
	}
	level, code := "INFO", 9
	if s.Status == "failed" || s.Status == "indeterminate" {
		span["status"] = object{"code": 2}
		level, code = "ERROR", 17
	}
	span["spanId"], span["attributes"] = id, attrs
	if s.Invocation > 0 || s.Operation != "" {
		return span, nil
	}
	return span, object{"timeUnixNano": end, "traceId": trace, "spanId": id, "severityText": level,
		"severityNumber": code, "body": object{"stringValue": "run " + s.Status}, "attributes": attrs}
}

func validParent(v string) bool {
	if len(v) != 55 || !strings.HasPrefix(v, "00-") || v[35] != '-' || v[52] != '-' ||
		v[3:35] == strings.Repeat("0", 32) || v[36:52] == strings.Repeat("0", 16) {
		return false
	}
	_, err := hex.DecodeString(v[3:35] + v[36:52] + v[53:])
	return err == nil && strings.ToLower(v) == v
}
