package simulation

import (
	"strings"
	"testing"
)

func TestQueueGrowthAndSensitivity(t *testing.T) {
	points := make([]Point, 16)
	for i := range points {
		points[i] = Point{AtUs: int64(i), Queued: i / 4}
	}
	if !growingQueue(points, 16) {
		t.Fatal("missed rising queue floors")
	}
	points[12].Queued = 0
	if growingQueue(points, 16) {
		t.Fatal("queue drained before the final burst")
	}
	r := Report{Candidate: Result{Metrics: Metrics{Arrivals: 10, Passed: 8, Completed: 8, P95Us: 10}}, Comparisons: []Comparison{
		{Kind: "step", Target: "slow", Metrics: Metrics{Arrivals: 10, Passed: 7, Completed: 7, P95Us: 1}},
		{Kind: "pool", Target: "gpu", Metrics: Metrics{Arrivals: 10, Passed: 10, Completed: 10, P95Us: 11}},
	}}
	if notes := findings(r); len(notes) != 1 || !strings.Contains(notes[0], "gpu") {
		t.Fatalf("credited latency wins with fewer completions: %v", notes)
	}
}
