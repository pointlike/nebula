package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"nebula/internal/engine"
	"nebula/internal/forecast"
	"nebula/internal/runs"
)

// Keep run-wide counts, live selection and recovery independent of which part
// of the graph is visible. Invocation IDs are contiguous and start at one.
type totals struct {
	Count      int       `json:"count"`
	Steps      int       `json:"steps"`
	Passed     int       `json:"passed"`
	Cached     int       `json:"cached"`
	Recoveries int       `json:"recoveries"`
	Waiting    int       `json:"waiting"`
	Unknown    int       `json:"unknown"`
	CanResume  bool      `json:"canResume"`
	Issue      engine.ID `json:"issue,omitempty"`
	Active     engine.ID `json:"active,omitempty"`
}

func summarize(d *runs.Detail) totals {
	t := totals{Count: len(d.Nodes), CanResume: true}
	// Follow must locate work outside the requested window without exposing
	// other pages' payloads. Prefer executing work to its queued siblings.
	var queued engine.ID
	waitKind := d.Reason
	switch d.Reason {
	case engine.WaitReasonSleep:
		waitKind = "timer"
	case engine.WaitReasonRetry:
		waitKind = "step"
	}
	for i := range d.Nodes {
		n := &d.Nodes[i]
		if n.Kind == "signal" && n.Status == engine.Waiting {
			t.Waiting++
		}
		// The reason breaks deadline ties. Children have no individual deadline.
		if t.Active == 0 && d.Status == engine.Waiting && n.Status == engine.Waiting &&
			n.Kind == waitKind && (n.Kind == "child" || n.Deadline == d.WakeAt) {
			t.Active = n.ID
		}
		if n.Kind != "step" {
			continue
		}
		if d.Status == "running" && t.Active == 0 {
			if n.Status == "running" {
				t.Active = n.ID
			} else if queued == 0 && (n.Status == engine.Ready || n.Status == engine.Dispatched) {
				queued = n.ID
			}
		}
		t.Steps++
		t.Recoveries += n.Recoveries
		if n.Status == "passed" {
			t.Passed++
		} else if n.Status == "failed" && t.Issue == 0 {
			t.Issue = n.ID
		}
		if n.Cache != nil && n.Cache.Status == "hit" {
			t.Cached++
		}
		if d.Status == "interrupted" && d.EndedAt == 0 && n.Status == "dispatched" && n.Failure == nil && (n.Timing == nil || n.EndedAt == 0) {
			t.Unknown++
			if t.Unknown == 1 {
				t.Issue = n.ID
			}
			if !n.CanRepeat() || n.Agent != "" && n.Agent != "local" {
				if t.CanResume {
					t.Issue = n.ID
				}
				t.CanResume = false
			}
		}
	}
	if t.Active == 0 {
		t.Active = queued
	}
	return t
}

func inspect(service runs.Service, observer forecast.Observer) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		id, view := q.Get("id"), q.Get("view")
		grant, ok := checkRun(w, r, id)
		if !ok {
			return
		}
		// This view summarizes previews for the standalone inspector. On a
		// coordinator only /api/run-artifact lists committed exports.
		if view == "artifacts" && grant != nil {
			forbidden(w)
			return
		}
		var offset, limit int
		var err error
		if q.Has("limit") {
			limit, err = strconv.Atoi(q.Get("limit"))
			if err == nil && q.Has("offset") {
				offset, err = strconv.Atoi(q.Get("offset"))
			}
			if err != nil || limit < 1 || limit > 500 || offset < 0 {
				http.Error(w, "invalid invocation window", http.StatusBadRequest)
				return
			}
		}

		// Window inspection loads preview batches. A plain journal read still
		// validates the entire graph and supplies all the recovery decisions.
		previews := grant == nil || grant.CanReadPreviews
		var d runs.Detail
		if limit != 0 && previews {
			d, err = service.InspectWindow(r.Context(), id, offset, limit)
		} else {
			d, err = service.Inspect(r.Context(), id, previews && view != "names")
		}
		if err != nil {
			respondRun(w, r, nil, err)
			return
		}
		if limit == 0 && view == "names" {
			names := make([]string, len(d.Nodes))
			for i := range d.Nodes {
				names[i] = d.Nodes[i].Name
			}
			respondRun(w, r, names, nil)
			return
		}
		now := time.Now()
		timing := d.Measure(now)
		var prediction *forecast.Prediction
		var progress *engine.Progress
		if view != "artifacts" && len(d.Nodes) != 0 {
			progress = d.Nodes[0].Progress
			window := observer
			window.Offset, window.Limit = offset, limit
			prediction = window.Predict(r.Context(), id, &d, now.UnixMicro(), func(ctx context.Context, child string) (runs.Detail, error) {
				if a := access(ctx); a != nil {
					if _, err := a.Check(ctx, child); err != nil || !a.valid() {
						return runs.Detail{}, runs.ErrNotFound
					}
				}
				return service.Inspect(ctx, child, false)
			})
		}
		var t *totals
		switch {
		case limit != 0:
			all := summarize(&d)
			t = &all
			from := min(offset, t.Count)
			d.Nodes = d.Nodes[from : from+min(limit, t.Count-from)]
		case view == "artifacts":
			d = artifactPreviews(d)
		}
		if a := access(r.Context()); a != nil && !a.All {
			redact(&d, previews)
		}
		respondRun(w, r, struct {
			runs.Detail
			runs.WallTime
			*RunAccess
			Totals   *totals              `json:"totals,omitempty"`
			Forecast *forecast.Prediction `json:"forecast,omitempty"`
			Progress *engine.Progress     `json:"progress,omitempty"`
		}{d, timing, grant, t, prediction, progress}, nil)
	}
}

// Run visibility does not grant infrastructure access. Keep the remote/local
// distinction used by recovery, without exposing worker identities or pins.
func redact(d *runs.Detail, previews bool) {
	agent := func(id string) string {
		if id != "" && id != "local" {
			return "remote"
		}
		return id
	}
	if !previews && (d.Failure == nil || d.Failure.Kind != "agent_access") {
		d.Error = ""
	}
	for i := range d.Nodes {
		n := &d.Nodes[i]
		n.Agent, n.Options = agent(n.Agent), nil
		if n.Cache != nil {
			n.Cache.Key, n.Cache.Reason = "", ""
		}
		if !previews {
			n.Error = ""
		}
		for j := range n.History {
			h := &n.History[j]
			h.Agent = agent(h.Agent)
			if !previews {
				h.Error = ""
			}
		}
	}
}

// Only inspect public previews, never private recovery checkpoints.
func artifactPreviews(d runs.Detail) runs.Detail {
	out := runs.Detail{Trace: engine.Trace{Status: d.Status}, Values: make(map[engine.ID]runs.Values)}
	for i := range d.Nodes {
		n := &d.Nodes[i]
		output := d.Values[n.ID].Output
		var ref struct{ Kind string }
		if n.Kind == "step" && len(output) != 0 && json.Unmarshal(output, &ref) == nil && ref.Kind == "tree" {
			out.Nodes = append(out.Nodes, engine.Node{Invocation: engine.Invocation{ID: n.ID, Name: n.Name, Kind: n.Kind}})
			out.Values[n.ID] = runs.Values{Output: output}
		}
	}
	return out
}
