package dashboard

import (
	"encoding/json"
	"net/http"
	"strconv"

	"nebula/internal/engine"
	"nebula/internal/runs"
)

// Keep run-wide counts and recovery decisions independent of which part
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
}

func summarize(d *runs.Detail) totals {
	t := totals{Count: len(d.Nodes), CanResume: true}
	for i := range d.Nodes {
		n := &d.Nodes[i]
		if n.Kind == "signal" && n.Status == engine.Waiting {
			t.Waiting++
		}
		if n.Kind != "step" {
			continue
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
	return t
}

func inspect(service runs.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if !q.Has("limit") {
			// A log can reference steps on other graph pages. Labels suffice
			// for filtering; neither histories nor previews are needed.
			if q.Get("view") == "names" {
				d, err := service.Inspect(r.Context(), q.Get("id"), false)
				names := make([]string, len(d.Nodes))
				for i := range d.Nodes {
					names[i] = d.Nodes[i].Name
				}
				respond(w, names, err)
				return
			}
			d, err := service.Inspect(r.Context(), q.Get("id"), true)
			if err == nil && q.Get("view") == "artifacts" {
				d = artifactPreviews(d)
			}
			respond(w, d, err)
			return
		}
		limit, err := strconv.Atoi(q.Get("limit"))
		offset := 0
		if err == nil && q.Has("offset") {
			offset, err = strconv.Atoi(q.Get("offset"))
		}
		if err != nil || limit < 1 || limit > 500 || offset < 0 {
			http.Error(w, "invalid invocation window", http.StatusBadRequest)
			return
		}
		d, err := service.InspectWindow(r.Context(), q.Get("id"), offset, limit)
		t := summarize(&d)
		from := min(offset, t.Count)
		d.Nodes = d.Nodes[from : from+min(limit, t.Count-from)]
		respond(w, struct {
			runs.Detail
			Totals totals `json:"totals"`
		}{d, t}, err)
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
