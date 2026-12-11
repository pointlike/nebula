// Package schedule calculates trigger slots without consulting a clock or store.
package schedule

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"time"
	_ "time/tzdata" // IANA fallback for minimal server images.
)

// Schedule is immutable. Intervals measure elapsed time; cron matches wall time.
type Schedule struct {
	every time.Duration
	cron  calendar
}

// Parse accepts exactly one five-field cron expression or fixed interval.
// The timezone defaults to UTC. "Local" would depend on the host's settings.
func Parse(cron, every, timezone string) (*Schedule, error) {
	if (cron == "") == (every == "") {
		return nil, errors.New("expected exactly one of cron or every")
	}
	loc, err := time.LoadLocation(timezone)
	if err != nil || timezone == "Local" || timezone == "localtime" || timezone == "posixrules" {
		return nil, fmt.Errorf("invalid IANA timezone %q", timezone)
	}
	s := &Schedule{}
	if every != "" {
		s.every, err = interval(every)
	} else {
		s.cron.location = loc
		err = s.cron.parse(cron)
	}
	if err != nil {
		return nil, err
	}
	return s, nil
}

var duration = regexp.MustCompile(`^(\d+(?:\.\d+)?)(ms|s|m|h|d)$`)

// Use the SDK duration units and precision. One day is always 24 hours.
func interval(text string) (time.Duration, error) {
	if parts := duration.FindStringSubmatch(text); parts != nil {
		n, err := strconv.ParseFloat(parts[1], 64)
		unit := map[string]float64{"ms": 1, "s": 1000, "m": 60000, "h": 3600000, "d": 86400000}[parts[2]]
		ms := math.Round(n * unit)
		if err == nil && ms >= 1000 && ms <= 36500*86400000 && ms/unit == n {
			return time.Duration(ms) * time.Millisecond, nil
		}
	}
	return 0, fmt.Errorf("invalid interval %q: expected whole milliseconds from 1s to 36500d", text)
}

// Next returns the first UTC slot strictly later than after. For an interval,
// after is the anchor, so callers should advance from the last scheduled slot.
func (s *Schedule) Next(after time.Time) time.Time {
	if s.every > 0 {
		return after.UTC().Add(s.every)
	}
	return s.cron.seek(after.UTC().Add(time.Nanosecond), 1)
}

// Due selects slots from [next, now] and advances past now even when dropping
// a backlog. "skip" allows one second of dispatch latency, "latest" keeps the
// last due slot, and "all" keeps at most limit slots, oldest first.
func (s *Schedule) Due(next, now time.Time, missed string, limit int) (occurrences []time.Time, following time.Time) {
	next, now = next.UTC(), now.UTC()
	if next.After(now) {
		return nil, next
	}

	var last time.Time
	if s.every > 0 {
		// Shift the truncation grid to the stored anchor. Unlike now.Sub(next),
		// this also works when the gap exceeds time.Duration's range.
		phase := next.Sub(next.Truncate(s.every))
		last = now.Add(-phase).Truncate(s.every).Add(phase)
	} else {
		last = s.cron.seek(now, -1)
	}
	following = s.Next(last)
	if missed == "skip" && now.Sub(last) > time.Second {
		return nil, following
	}
	if missed != "all" || limit <= 1 || last.Equal(next) {
		return []time.Time{last}, following
	}

	// Work backwards so even a long outage costs only the retained suffix.
	occurrences = make([]time.Time, 0, limit)
	for !last.Before(next) {
		occurrences = append(occurrences, last)
		if last.Equal(next) || len(occurrences) == limit {
			break
		}
		if s.every > 0 {
			last = last.Add(-s.every)
		} else {
			last = s.cron.seek(last.Add(-time.Nanosecond), -1)
		}
	}
	slices.Reverse(occurrences)
	return occurrences, following
}
