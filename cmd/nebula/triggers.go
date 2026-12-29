package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"nebula/internal/orchestration"
	"nebula/internal/schedule"
	"nebula/internal/trigger"
)

type triggerView struct {
	trigger.Trigger
	SecretReady bool `json:"secretReady,omitempty"`
}

func viewTrigger(t trigger.Trigger) triggerView {
	return triggerView{t, t.SecretEnv != "" && os.Getenv(t.SecretEnv) != ""}
}

func (c *coordinator) triggerRoutes(mux *http.ServeMux) {
	store := c.ledger.Catalog.Triggers
	mux.HandleFunc("GET /api/triggers", func(w http.ResponseWriter, r *http.Request) {
		items, err := store.List(r.Context())
		list := make([]triggerView, len(items))
		for i, t := range items {
			list[i] = viewTrigger(t)
		}
		catalogResponse(w, 200, list, err)
	})
	mux.HandleFunc("POST /api/triggers", func(w http.ResponseWriter, r *http.Request) {
		var t trigger.Trigger
		err := decodeBody(w, r, 2<<20, &t)
		if err == nil {
			t, err = store.Edit(r.Context(), t, "save")
		}
		catalogResponse(w, 200, viewTrigger(t), err)
	})
	for _, action := range []string{"pause", "resume", "delete"} {
		mux.HandleFunc("POST /api/triggers/{id}/"+action, func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				Version int64 `json:"version"`
			}
			err := decodeBody(w, r, 4096, &body)
			if err == nil {
				_, err = store.Edit(r.Context(), trigger.Trigger{ID: r.PathValue("id"), Version: body.Version}, action)
			}
			catalogResponse(w, 200, true, err)
		})
	}
	mux.HandleFunc("POST /api/triggers/preview", func(w http.ResponseWriter, r *http.Request) {
		var body struct{ ID, Cron, Every, Timezone string }
		if err := decodeBody(w, r, 8192, &body); err != nil {
			catalogResponse(w, 0, nil, err)
			return
		}
		var anchor int64
		if body.ID != "" {
			t, err := store.Get(r.Context(), body.ID)
			if err != nil {
				catalogResponse(w, 0, nil, err)
				return
			}
			body.Cron, body.Every, body.Timezone, anchor = t.Cron, t.Every, t.Timezone, t.NextAt
		}
		timer, err := schedule.Parse(body.Cron, body.Every, body.Timezone)
		if err != nil {
			catalogResponse(w, 0, nil, err)
			return
		}
		next := time.Now()
		if anchor > 0 {
			// Active intervals follow the saved phase, even when previewed
			// shortly before the next deadline or during catch-up.
			_, next = timer.Due(time.UnixMicro(anchor), next, "latest", 1)
		} else {
			next = timer.Next(next)
		}
		times := make([]int64, 5)
		for i := range times {
			if next.IsZero() {
				http.Error(w, "no future occurrences", 400)
				return
			}
			times[i] = next.UnixMicro()
			next = timer.Next(next)
		}
		catalogResponse(w, 200, times, nil)
	})
	mux.HandleFunc("GET /api/triggers/{id}/deliveries", func(w http.ResponseWriter, r *http.Request) {
		items, err := store.History(r.Context(), r.PathValue("id"))
		catalogResponse(w, 200, items, err)
	})
	mux.HandleFunc("POST /api/triggers/{id}/test", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Payload json.RawMessage `json:"payload"`
		}
		if err := decodeBody(w, r, 2<<20, &body); err != nil {
			catalogResponse(w, 0, nil, err)
			return
		}
		t, err := store.Get(r.Context(), r.PathValue("id"))
		if err != nil {
			catalogResponse(w, 0, nil, err)
			return
		}
		if t.Kind == "webhook" {
			if len(body.Payload) == 0 {
				http.Error(w, "missing payload", 400)
				return
			}
			body.Payload, err = trigger.Normalize(t.Kind, "", body.Payload)
			if err != nil {
				catalogResponse(w, 0, nil, err)
				return
			}
		}
		catalogResponse(w, 200, c.testDelivery(r.Context(), t, body.Payload), nil)
	})
	mux.HandleFunc("POST /api/triggers/{id}/replay", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Delivery string `json:"delivery"`
		}
		var id string
		err := decodeBody(w, r, 4096, &body)
		if err == nil {
			id, err = store.Replay(r.Context(), r.PathValue("id"), body.Delivery)
		}
		catalogResponse(w, 202, map[string]string{"deliveryId": id}, err)
	})
}

func authenticateHook(t trigger.Trigger, h http.Header, body []byte) bool {
	policy := orchestration.SourceSpec{
		Authentication: t.Authentication, SecretEnv: t.SecretEnv,
		Header: "X-Nebula-Signature", Prefix: "sha256=", Encoding: "hex",
	}
	switch t.Kind {
	case "github":
		policy.Header = "X-Hub-Signature-256"
	case "gitlab":
		policy.Header = "X-Gitlab-Token"
	}
	return verifyCredential(policy, h, body)
}

func verifyCredential(policy orchestration.SourceSpec, h http.Header, body []byte) bool {
	header := policy.Header
	if policy.Authentication == "bearer" {
		header = "Authorization"
	}
	key, values := os.Getenv(policy.SecretEnv), h.Values(header)
	if key == "" || len(values) != 1 {
		return false
	}
	switch policy.Authentication {
	case "bearer":
		return subtle.ConstantTimeCompare([]byte(values[0]), []byte("Bearer "+key)) == 1
	case "token":
		return subtle.ConstantTimeCompare([]byte(values[0]), []byte(key)) == 1
	case "hmac":
		raw, ok := strings.CutPrefix(values[0], policy.Prefix)
		if !ok || len(raw) > sha256.Size*2 {
			return false
		}
		var sig []byte
		var err error
		switch policy.Encoding {
		case "hex":
			sig, err = hex.DecodeString(raw)
		case "base64":
			sig, err = base64.StdEncoding.Strict().DecodeString(raw)
		}
		if err != nil || len(sig) != sha256.Size {
			return false
		}
		mac := hmac.New(sha256.New, []byte(key))
		if policy.TimestampHeader != "" {
			values := h.Values(policy.TimestampHeader)
			if len(values) != 1 {
				return false
			}
			at, err := strconv.ParseInt(values[0], 10, 64)
			now := time.Now().Unix()
			if err != nil || at < now-policy.ToleranceSeconds || at > now+policy.ToleranceSeconds {
				return false
			}
			// Bind freshness to the signature. A replay cannot update the
			// timestamp independently of the signed body.
			mac.Write([]byte(values[0] + "."))
		}
		mac.Write(body)
		return hmac.Equal(sig, mac.Sum(nil))
	}
	return false
}

func readHook(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	controller := http.NewResponseController(w)
	controller.SetReadDeadline(time.Now().Add(10 * time.Second))
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	controller.SetReadDeadline(time.Time{})
	if err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			http.Error(w, "event exceeds 1 MiB", 413)
		} else {
			http.Error(w, "cannot read event", 400)
		}
		return nil, false
	}
	return body, true
}

// This handler has its own authentication boundary. Never route a hook
// credential through the administrative API or log its body or headers.
func (c *coordinator) hook(w http.ResponseWriter, r *http.Request) {
	store := c.ledger.Catalog.Triggers
	t, err := store.Get(r.Context(), r.PathValue("id"))
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		w.Header().Set("Retry-After", "1")
		http.Error(w, "delivery unavailable", 503)
		return
	}
	if t.SecretEnv == "" {
		http.NotFound(w, r)
		return
	}
	body, ok := readHook(w, r)
	if !ok {
		return
	}
	if !authenticateHook(t, r.Header, body) {
		http.Error(w, "invalid webhook credential", 401)
		return
	}
	if t.Paused {
		http.Error(w, "trigger paused", 409)
		return
	}
	if !utf8.Valid(body) || !json.Valid(body) {
		http.Error(w, "expected a JSON payload", 400)
		return
	}
	key, kind := r.Header.Get("Idempotency-Key"), ""
	switch t.Kind {
	case "github":
		key, kind = r.Header.Get("X-GitHub-Delivery"), r.Header.Get("X-GitHub-Event")
	case "gitlab":
		if key == "" {
			key = r.Header.Get("X-Gitlab-Event-UUID")
		}
		kind = r.Header.Get("X-Gitlab-Event")
	}
	if len(key) > 256 || !utf8.ValidString(key) || t.Kind != "webhook" && (key == "" || kind == "") {
		http.Error(w, "invalid delivery ID or missing provider headers", 400)
		return
	}
	event, err := trigger.Normalize(t.Kind, kind, body)
	if err != nil {
		http.Error(w, "invalid provider payload", 400)
		return
	}
	id, duplicate, err := store.Receive(r.Context(), t, key, event)
	if errors.Is(err, trigger.ErrConflict) {
		http.Error(w, err.Error(), 409)
		return
	}
	if err != nil {
		w.Header().Set("Retry-After", "1")
		http.Error(w, "delivery unavailable", 503)
		return
	}
	status := "accepted"
	if duplicate {
		status = "duplicate"
	}
	catalogResponse(w, 202, map[string]string{"deliveryId": id, "status": status}, nil)
}
