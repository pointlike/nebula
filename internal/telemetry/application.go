package telemetry

import (
	"encoding/json"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// Application is an explicitly enabled, process-local export view. Each
// measurement remains independently available in its run even if a series
// doesn't fit here. Never evict and silently reset an existing counter.
type Application struct {
	mu     sync.Mutex
	series map[string]*Series
}

const seriesLimit = 256

var (
	labelName = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9._-]{0,63}$`)
	// Prefix user labels and encode punctuation injectively; in particular
	// neither "name" nor "le" can override an exporter label.
	labelEscape = strings.NewReplacer("_", "__", ".", "_d", "-", "_h")
	limits      = [...]float64{0, .001, .01, .1, 1, 10, 100, 1e3, 1e4, 1e5, 1e6, 1e7, 1e8, 1e9}
)

type Series struct {
	Kind   string
	Labels map[string]string
	Value  float64
	Counts [len(limits) + 1]uint64
}

func (a *Application) Record(kind, name string, value float64, labels map[string]string) bool {
	if !labelName.MatchString(name) || len(labels) > 8 || math.IsNaN(value) || math.IsInf(value, 0) ||
		(kind != "gauge" && kind != "histogram" && (kind != "counter" || value < 0)) {
		return false
	}
	dims := map[string]string{"name": name}
	for k, v := range labels {
		if !labelName.MatchString(k) || len(v) > 512 || strings.ContainsRune(v, 0) {
			return false
		}
		dims["tag_"+labelEscape.Replace(k)] = v
	}
	b, _ := json.Marshal(dims) // sorted keys, unambiguous boundaries
	key := kind + string(b)
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.series[key]
	if s == nil {
		if len(a.series) >= seriesLimit {
			return false
		}
		if a.series == nil {
			a.series = make(map[string]*Series)
		}
		s = &Series{Kind: kind, Labels: dims}
		a.series[key] = s
	}
	if kind == "gauge" {
		s.Value = value
		return true
	}
	if math.IsInf(s.Value+value, 0) {
		return false
	}
	s.Value += value
	if kind == "histogram" {
		i, _ := slices.BinarySearch(limits[:], value)
		s.Counts[i]++
	}
	return true
}

func (a *Application) Snapshot() []Series {
	a.mu.Lock()
	out := make([]Series, 0, len(a.series))
	for _, s := range a.series {
		out = append(out, *s)
	}
	a.mu.Unlock()
	// Registered labels never change. Detach them outside the writer lock.
	for i := range out {
		out[i].Labels = maps.Clone(out[i].Labels)
	}
	return out
}

func visitApplication(series []Series, fn func(string, string, string, map[string]string, float64)) {
	for _, kind := range []string{"counter", "gauge", "histogram"} {
		for _, s := range series {
			if s.Kind != kind {
				continue
			}
			switch kind {
			case "counter":
				fn("nebula_app_counter_total", "Application counter.", kind, s.Labels, s.Value)
			case "gauge":
				fn("nebula_app_gauge", "Latest application gauge value.", kind, s.Labels, s.Value)
			case "histogram":
				const help = "Application samples in author-defined units."
				labels := maps.Clone(s.Labels)
				var cumulative uint64
				for i, n := range s.Counts {
					cumulative += n
					labels["le"] = "+Inf"
					if i < len(limits) {
						labels["le"] = strconv.FormatFloat(limits[i], 'f', -1, 64)
					}
					fn("nebula_app_histogram_bucket", help, kind, labels, float64(cumulative))
				}
				fn("nebula_app_histogram_sum", help, kind, s.Labels, s.Value)
				fn("nebula_app_histogram_count", help, kind, s.Labels, float64(cumulative))
			}
		}
	}
}
