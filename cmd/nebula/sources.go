package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"nebula/internal/orchestration"
	"nebula/internal/project"
	"nebula/internal/telemetry/export/otlp"
	"nebula/internal/trigger"
)

type sourceView struct {
	trigger.Source
	SecretReady bool `json:"secretReady"`
}

// Only the two write-only ingestion endpoints use source credentials. The
// catalog, test fixtures, subscription outcomes and controls require an admin.
func (c *coordinator) sourceRoutes(admin, ingress *http.ServeMux) {
	store := c.ledger.Catalog.Triggers
	ingress.HandleFunc("POST /v1/sources/{id}/events", c.ingest("external"))
	ingress.HandleFunc("POST /v1/sources/{id}/webhook", c.ingest("webhook"))
	admin.HandleFunc("GET /api/sources", func(w http.ResponseWriter, r *http.Request) {
		items, err := store.Sources(r.Context())
		list := make([]sourceView, len(items))
		for i, src := range items {
			list[i] = sourceView{src, os.Getenv(src.SecretEnv) != ""}
		}
		catalogResponse(w, 200, list, err)
	})
	for _, action := range []string{"pause", "resume"} {
		admin.HandleFunc("POST /api/sources/{id}/"+action, func(w http.ResponseWriter, r *http.Request) {
			var body struct{ Version int64 }
			err := decodeBody(w, r, 4096, &body)
			if err == nil {
				err = store.PauseSource(r.Context(), r.PathValue("id"), body.Version, action == "pause")
			}
			catalogResponse(w, 200, true, err)
		})
	}
	admin.HandleFunc("GET /api/sources/{id}/events", func(w http.ResponseWriter, r *http.Request) {
		list, err := store.SourceHistory(r.Context(), r.PathValue("id"))
		catalogResponse(w, 200, list, err)
	})
	admin.HandleFunc("POST /api/sources/{id}/test", c.testSource)
}

// Parse only the v1 envelope; leave arbitrary JSON data on its original
// numeric representation. Duplicate fields must not change the event ID.
func envelope(body []byte) (string, json.RawMessage, error) {
	d := json.NewDecoder(bytes.NewReader(body))
	token, err := d.Token()
	if err != nil || token != json.Delim('{') {
		return "", nil, trigger.ErrEvent
	}
	var key string
	var e trigger.Event
	seen := map[string]bool{}
	for d.More() {
		field, err := d.Token()
		if err != nil {
			return "", nil, err
		}
		name := field.(string)
		if seen[name] {
			return "", nil, trigger.ErrEvent
		}
		seen[name] = true
		switch name {
		case "id":
			err = d.Decode(&key)
		case "type":
			err = d.Decode(&e.Type)
		case "data":
			err = d.Decode(&e.Data)
		default:
			return "", nil, trigger.ErrEvent
		}
		if err != nil {
			return "", nil, err
		}
	}
	// The caller has already checked the syntax of the entire document.
	if !project.ValidID(e.Type) || len(e.Data) == 0 {
		return "", nil, trigger.ErrEvent
	}
	// Match direct signals: count compact UTF-8 data without expanding HTML.
	// The receipt digest still uses the original escaped representation.
	var raw bytes.Buffer
	enc := json.NewEncoder(&raw)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(e); err != nil {
		return "", nil, err
	}
	return key, bytes.TrimSuffix(raw.Bytes(), []byte("\n")), nil
}

type webhookInput struct {
	Event   string            `json:"event"`
	Headers map[string]string `json:"headers"`
	Body    json.RawMessage   `json:"body"`
}

var errSourceEnvelope = errors.New("invalid event envelope or headers")

func webhookEvent(src orchestration.SourceSpec, header http.Header, body json.RawMessage) (json.RawMessage, error) {
	e := webhookInput{Headers: map[string]string{}, Body: body}
	if src.EventHeader != "" {
		if len(header.Values(src.EventHeader)) != 1 || header.Get(src.EventHeader) == "" {
			return nil, errSourceEnvelope
		}
		e.Event = header.Get(src.EventHeader)
	}
	for _, name := range src.Headers {
		values := header.Values(name)
		if len(values) > 1 {
			return nil, errSourceEnvelope
		}
		if len(values) == 1 {
			e.Headers[strings.ToLower(name)] = values[0]
		}
	}
	return json.Marshal(e)
}

func (c *coordinator) ingest(kind string) http.HandlerFunc {
	store := c.ledger.Catalog.Triggers
	return func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		w.Header().Set("Cache-Control", "no-store")
		ctx := r.Context()
		src, err := store.GetSource(ctx, r.PathValue("id"))
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			w.Header().Set("Retry-After", "1")
			http.Error(w, "source unavailable", 503)
			return
		}
		if src.Kind != kind {
			http.NotFound(w, r)
			return
		}
		// Only a signature needs the original body. Reject unauthorized
		// producers before buffering their uploads whenever possible.
		if src.Authentication != "hmac" && !verifyCredential(src.SourceSpec, r.Header, nil) {
			http.Error(w, "invalid source credential", 401)
			return
		}
		body, ok := readHook(w, r)
		if !ok {
			return
		}
		if src.Authentication == "hmac" && !verifyCredential(src.SourceSpec, r.Header, body) {
			http.Error(w, "invalid source credential", 401)
			return
		}
		if !utf8.Valid(body) || !json.Valid(body) {
			http.Error(w, "expected UTF-8 JSON", 400)
			return
		}
		var key string
		var raw json.RawMessage
		if kind == "external" {
			key, raw, err = envelope(body)
		} else if values := r.Header.Values(src.DeliveryHeader); len(values) == 1 {
			key = values[0]
		}
		if err != nil || strings.TrimSpace(key) == "" || len(key) > 256 || !utf8.ValidString(key) {
			http.Error(w, errSourceEnvelope.Error(), 400)
			return
		}
		settings := c.management().Config.Settings
		limits := trigger.Limits{Events: settings.MaxPendingEvents, Bytes: settings.MaxPendingBytes}
		var receipt trigger.Receipt
		if kind == "webhook" {
			receipt, err = store.IngestWebhook(ctx, src, key, func(spec orchestration.SourceSpec) (json.RawMessage, error) {
				return webhookEvent(spec, r.Header, body)
			}, limits)
		} else {
			receipt, err = store.Ingest(ctx, src, key, raw, limits)
		}
		switch {
		case err == nil:
			if receipt.Signaled {
				c.notifyWake()
			}
			if c.obs != nil {
				if receipt.Status == "duplicate" {
					c.obs.Sources.Duplicates.Add(1)
				} else {
					c.obs.Sources.Accepted.Add(1)
					if c.obs.traces != nil {
						span := otlp.Span{Operation: "nebula.ingest", EventID: receipt.ReceiptID, Status: "accepted",
							Start: start.UnixMicro(), End: time.Now().UnixMicro()}
						if header := r.Header.Get("traceparent"); len(header) == 55 {
							span.Link = header
						}
						c.obs.traces.Record(span)
					}
				}
			}
			catalogResponse(w, http.StatusAccepted, receipt, nil)
		case errors.Is(err, errSourceEnvelope):
			http.Error(w, errSourceEnvelope.Error(), 400)
		case errors.Is(err, trigger.ErrEventID):
			http.Error(w, trigger.ErrEventID.Error(), 409)
		case errors.Is(err, trigger.ErrEventSize):
			http.Error(w, trigger.ErrEventSize.Error(), 413)
		case errors.Is(err, trigger.ErrEvent):
			// A decoder's thrown message can include payload data. Only an
			// administrator running a test should see those diagnostics.
			http.Error(w, "source rejected the event", 422)
		case errors.Is(err, trigger.ErrSaturated):
			w.Header().Set("Retry-After", "1")
			http.Error(w, trigger.ErrSaturated.Error(), 429)
		default:
			w.Header().Set("Retry-After", "1")
			http.Error(w, "source unavailable", 503)
		}
	}
}

type subscriptionTest struct {
	TriggerID string `json:"triggerId"`
	Name      string `json:"name"`
	testDelivery
}

func (c *coordinator) testSource(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Payload    json.RawMessage `json:"payload"`
		Normalized bool            `json:"normalized"`
	}
	if err := decodeBody(w, r, 2<<20, &body); err != nil {
		catalogResponse(w, 0, nil, err)
		return
	}
	ctx := r.Context()
	store := c.ledger.Catalog.Triggers
	src, err := store.GetSource(ctx, r.PathValue("id"))
	if err != nil {
		catalogResponse(w, 0, nil, err)
		return
	}
	out := struct {
		Status  string                     `json:"status"`
		Error   string                     `json:"error,omitempty"`
		Event   *trigger.Event             `json:"event,omitempty"`
		Signal  *orchestration.SignalRoute `json:"signal,omitempty"`
		Results []subscriptionTest         `json:"results"`
	}{Status: "filtered", Results: []subscriptionTest{}}
	raw := body.Payload
	if body.Normalized {
		// Retention stores the decoder output, never the original request.
		// Skip only the VM on this local copy. Decode still checks the
		// published event types and validates any signal envelope.
		src.Dynamic = false
	}
	if src.Kind == "external" || body.Normalized {
		// Use the same strict field and event-name checks as live ingress.
		// Previews do not require a sender ID.
		_, raw, err = envelope(raw)
	} else {
		var e webhookInput
		if err = json.Unmarshal(raw, &e); err == nil && e.Body != nil {
			h := http.Header{}
			if src.EventHeader != "" {
				h.Set(src.EventHeader, e.Event)
			}
			for key, value := range e.Headers {
				h.Add(key, value)
			}
			raw, err = webhookEvent(src.SourceSpec, h, e.Body)
		} else {
			err = errors.New("expected a webhook body")
		}
	}
	var event trigger.Event
	if err == nil {
		event, err = store.Decode(ctx, src, raw)
	}
	if err != nil {
		out.Status, out.Error = "invalid", err.Error()
	} else if event.Type != "" {
		out.Event = &event
		if route, ok := src.Signals[event.Type]; ok {
			// Decode already validated the address and data. A preview
			// matches the route without looking up or changing a live run.
			out.Status, out.Signal = "matched", &route
		}
		items, err := store.Subscriptions(ctx, src.ID)
		if err != nil {
			catalogResponse(w, 0, nil, err)
			return
		}
		data, _ := json.Marshal(event)
		for _, t := range items {
			result := c.testDelivery(ctx, t, data)
			if result.Status == "matched" || result.Status == "invalid" && out.Status == "filtered" {
				out.Status = result.Status
			}
			out.Results = append(out.Results, subscriptionTest{t.ID, t.Name, result})
		}
	}
	catalogResponse(w, 200, out, nil)
}
