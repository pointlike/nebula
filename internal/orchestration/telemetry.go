package orchestration

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/grafana/sobek"

	"nebula/internal/engine"
)

var telemetryName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._-]{0,63}$`)

// Do not coerce untrusted hook arguments (including fractional numbers)
// or allow a pipeline to supply its own timestamp.
func progressSample(vm *sobek.Runtime, call sobek.FunctionCall) engine.Progress {
	count := func(v sobek.Value) int64 {
		if sobek.IsNumber(v) {
			f := v.ToFloat()
			if float64(int64(f)) == f {
				return int64(f)
			}
		}
		panic(vm.NewTypeError("Invalid progress count"))
	}
	p := engine.Progress{Completed: count(call.Argument(0)), Total: count(call.Argument(1))}
	if unit := call.Argument(2); !sobek.IsUndefined(unit) {
		s, ok := unit.(sobek.String)
		if !ok || s.Length() == 0 || s.Length() > 24 {
			panic(vm.NewTypeError("Invalid progress unit"))
		}
		p.Unit = s.String()
	}
	if !p.Valid() {
		panic(vm.NewTypeError("Invalid progress sample"))
	}
	return p
}

// The VM can call a hook directly. Enforce the wire limits here too, before
// any data enters the journal. Replaying a prefix reconstructs the same budget.
type telemetry struct {
	records, bytes int
	series         map[string]struct{}
}

func installTelemetry(vm *sobek.Runtime, turn *engine.Turn) error {
	var t telemetry
	return vm.Set("__nebulaObserve", func(call sobek.FunctionCall) sobek.Value {
		raw, ok := call.Argument(0).(sobek.String)
		if !ok || raw.Length() > 8192 {
			panic(vm.NewTypeError("Invalid or oversized telemetry record"))
		}
		if err := t.append(turn, raw.String()); err != nil {
			panic(vm.NewTypeError("%s", err))
		}
		return sobek.Undefined()
	})
}

func (t *telemetry) append(turn *engine.Turn, raw string) error {
	if len(raw) > 8192 || t.bytes+len(raw) > 1<<20 || t.records >= 4096 {
		return errors.New("Telemetry limit exceeded")
	}
	var wire struct {
		engine.ObservationRecord
		Value  *float64       `json:"value"`
		Fields map[string]any `json:"fields"`
	}
	if err := json.Unmarshal([]byte(raw), &wire); err != nil {
		return errors.New("invalid telemetry record")
	}
	o := wire.ObservationRecord
	switch o.Kind {
	case "log":
		switch o.Level {
		case "debug", "info", "warn", "error":
		default:
			return errors.New("invalid log level")
		}
		if o.Name != "" || o.Description != "" || wire.Value != nil || len(o.Labels) != 0 ||
			strings.TrimSpace(o.Message) == "" || utf8.RuneCountInString(o.Message) > 2048 || len(wire.Fields) > 16 {
			return errors.New("invalid log entry")
		}
		for key, value := range wire.Fields {
			if !telemetryName.MatchString(key) || !logScalar(value) {
				return errors.New("invalid log field")
			}
		}
		if len(wire.Fields) != 0 {
			// Canonical field order and escaping survive a journal round trip.
			o.Fields, _ = json.Marshal(wire.Fields)
		}
	case "counter", "gauge", "histogram":
		if !telemetryName.MatchString(o.Name) || utf8.RuneCountInString(o.Description) > 256 ||
			wire.Value == nil || (o.Kind == "counter" && *wire.Value < 0) || len(o.Labels) > 8 ||
			o.Level != "" || o.Message != "" || wire.Fields != nil {
			return errors.New("invalid metric")
		}
		o.Value = *wire.Value
		for key, value := range o.Labels {
			if !telemetryName.MatchString(key) || utf8.RuneCountInString(value) > 128 {
				return errors.New("invalid metric label")
			}
		}
		if t.series == nil {
			t.series = make(map[string]struct{})
		}
		key := o.Kind + ":" + o.Name
		if len(o.Labels) != 0 {
			// encoding/json sorts map keys, regardless of declaration order.
			labels, _ := json.Marshal(o.Labels)
			key += ":" + string(labels)
		}
		if _, ok := t.series[key]; !ok {
			if len(t.series) >= 256 {
				return errors.New("Metric series limit exceeded")
			}
			t.series[key] = struct{}{}
		}
	default:
		return errors.New("invalid telemetry kind")
	}
	t.records++
	t.bytes += len(raw)
	turn.Observations = append(turn.Observations, o)
	return nil
}

func logScalar(value any) bool {
	switch v := value.(type) {
	case string:
		return utf8.RuneCountInString(v) <= 1024
	case nil, bool, float64:
		return true
	}
	return false
}
