package telemetry

import (
	"fmt"
	"math"
	"testing"
)

func TestBoundedApplicationSeries(t *testing.T) {
	var a Application
	labels := map[string]string{"le": "user", "target": "abc"}
	if !a.Record("histogram", "build.size", 2, labels) || !a.Record("histogram", "build.size", 12, labels) {
		t.Fatal("samples rejected")
	}
	labels["le"] = "changed"
	if a.Record("gauge", "invalid value", math.Inf(1), nil) || a.Record("counter", "invalid", -1, nil) {
		t.Fatal("accepted invalid values")
	}
	for i := 1; i < seriesLimit; i++ {
		if !a.Record("counter", fmt.Sprint("counter", i), 1, nil) {
			t.Fatal("rejected series within budget")
		}
	}
	if a.Record("counter", "extra", 1, nil) || !a.Record("counter", "counter1", 1, nil) {
		t.Fatal("capacity should only reject new series")
	}
	found := 0
	visitApplication(a.Snapshot(), func(name, _, _ string, labels map[string]string, value float64) {
		switch {
		case name == "nebula_app_counter_total" && labels["name"] == "counter1" && value == 2:
			found++
		case name == "nebula_app_histogram_bucket" && labels["le"] == "10" && value == 1 && labels["tag_le"] == "user":
			found++
		case name == "nebula_app_histogram_sum" && value == 14:
			found++
		}
	})
	if found != 3 {
		t.Fatal("unexpected series values")
	}
}
