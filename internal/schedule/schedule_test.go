package schedule_test

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
	"time"

	"nebula/internal/schedule"
)

func parse(t testing.TB, cron, every, zone string) *schedule.Schedule {
	t.Helper()
	s, err := schedule.Parse(cron, every, zone)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// sdk/preview.test.ts runs the same vectors through the public Node SDK.
func TestSlots(t *testing.T) {
	raw, err := os.ReadFile("testdata/slots.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Cron, Every, Timezone string
		From                  time.Time
		Slots                 []time.Time
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.Cron+tc.Every+tc.Timezone, func(t *testing.T) {
			s := parse(t, tc.Cron, tc.Every, tc.Timezone)
			at := tc.From
			for _, want := range tc.Slots {
				at = s.Next(at)
				if !at.Equal(want) {
					t.Fatalf("next = %v, want %v", at, want)
				}
			}
			// Reverse search must visit exactly the same instants, including
			// the earlier side of a fold and the slot right on the boundary.
			got, following := s.Due(tc.Slots[0], at, "all", 10)
			if !slices.Equal(got, tc.Slots) || !following.After(at) {
				t.Fatalf("due = %v, following = %v, want %v", got, following, tc.Slots)
			}
		})
	}
}

func TestInvalidSchedule(t *testing.T) {
	for _, tc := range [][3]string{
		{}, {"* * * * *", "1m", ""}, {"", "1h", "Local"}, {"0 0 * * *", "", "Wrong/Zone"},
		{"@daily"}, {"* * * *"}, {"* * * * * *"}, {"60 * * * *"}, {"* 24 * * *"},
		{"* * 0 * *"}, {"* * * 13 *"}, {"* * * * 8"}, {"0 1 31 APR,JUN *"},
		{"0 1 30-31 FEB *"}, {"*/0 * * * *"}, {"1, * * * *"}, {"0 2-1 * * *"},
		{"1//2 * * * *"}, {"1/2/3 * * * *"}, {"* * * JAN-BOGUS *"}, {"* * * * -1"},
		{"", "0s"}, {"", "999ms"}, {"", "-2s"}, {"", "1.0001s"}, {"", "2"},
		{"", "1e2h"}, {"", "36501d"}, {"", "99999999999999999999h"},
	} {
		if _, err := schedule.Parse(tc[0], tc[1], tc[2]); err == nil {
			t.Errorf("accepted %q", tc)
		}
	}
}

func TestIntervalAnchor(t *testing.T) {
	// Deliberately exceed time.Duration's range and keep a subsecond phase.
	first := time.Date(1500, 1, 1, 12, 3, 5, 987654321, time.UTC)
	last := first.AddDate(1000, 0, 0)
	s := parse(t, "", "15m", "Asia/Kathmandu")
	got, following := s.Due(first, last.Add(14*time.Minute), "all", 3)
	want := []time.Time{last.Add(-30 * time.Minute), last.Add(-15 * time.Minute), last}
	if !slices.Equal(got, want) || !following.Equal(last.Add(15*time.Minute)) {
		t.Fatalf("due = %v, following = %v", got, following)
	}
	if got := parse(t, "", "36500d", "").Next(first); !got.Equal(first.Add(36500 * 24 * time.Hour)) {
		t.Errorf("maximum interval: %v", got)
	}
}

func TestMissedPolicies(t *testing.T) {
	first := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	last := first.AddDate(50, 0, 0)
	for _, s := range []*schedule.Schedule{parse(t, "*/5 * * * *", "", ""), parse(t, "", "5m", "")} {
		for _, tc := range []struct {
			policy string
			now    time.Time
			want   []time.Time
			next   time.Time
		}{
			{"all", first.Add(-1), nil, first},
			{"all", first, []time.Time{first}, first.Add(5 * time.Minute)},
			{"all", last.Add(time.Minute), []time.Time{last.Add(-5 * time.Minute), last}, last.Add(5 * time.Minute)},
			{"latest", last.Add(5*time.Minute - 1), []time.Time{last}, last.Add(5 * time.Minute)},
			{"skip", last.Add(time.Second), []time.Time{last}, last.Add(5 * time.Minute)},
			{"skip", last.Add(time.Second + 1), nil, last.Add(5 * time.Minute)},
		} {
			got, following := s.Due(first, tc.now, tc.policy, 2)
			if !slices.Equal(got, tc.want) || !following.Equal(tc.next) {
				t.Errorf("%s at %v: got (%v, %v), want (%v, %v)", tc.policy, tc.now, got, following, tc.want, tc.next)
			}
		}
	}
}

func BenchmarkNext100K(b *testing.B) {
	for name, s := range map[string]*schedule.Schedule{
		"interval": parse(b, "", "1s", ""),
		"UTC":      parse(b, "*/5 * * * *", "", ""),
		"zoned":    parse(b, "*/5 * * * *", "", "America/New_York"),
	} {
		b.Run(name, func(b *testing.B) {
			start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			for b.Loop() {
				at := start
				for range 100_000 {
					at = s.Next(at)
				}
			}
			b.ReportMetric(100_000, "slots/op")
		})
	}
}

func BenchmarkDueAfterOutage(b *testing.B) {
	first := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	now := first.AddDate(50, 0, 0)
	s := parse(b, "* * * * *", "", "America/New_York")
	for _, policy := range []string{"latest", "all"} {
		b.Run(policy, func(b *testing.B) {
			for b.Loop() {
				s.Due(first, now, policy, 10)
			}
		})
	}
}
