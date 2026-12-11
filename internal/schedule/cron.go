package schedule

import (
	"errors"
	"fmt"
	"math/bits"
	"slices"
	"strconv"
	"strings"
	"time"
)

type calendar struct {
	location                      *time.Location
	minute, hour, day, month, dow field
	eitherDay                     bool
}

// Each field fits in one word, indexed by the value on the clock/calendar.
type field uint64

func (f field) has(n int) bool { return f&(1<<n) != 0 }

func (c *calendar) parse(text string) error {
	parts := strings.Fields(text)
	if len(parts) != 5 {
		return errors.New("expected five cron fields: minute hour day month weekday")
	}
	for i, spec := range []struct {
		field    *field
		min, max int
		names    []string
	}{
		{&c.minute, 0, 59, nil},
		{&c.hour, 0, 23, nil},
		{&c.day, 1, 31, nil},
		{&c.month, 1, 12, []string{"JAN", "FEB", "MAR", "APR", "MAY", "JUN", "JUL", "AUG", "SEP", "OCT", "NOV", "DEC"}},
		{&c.dow, 0, 7, []string{"SUN", "MON", "TUE", "WED", "THU", "FRI", "SAT"}},
	} {
		*spec.field = parseField(parts[i], spec.min, spec.max, spec.names)
		if *spec.field == 0 {
			return fmt.Errorf("invalid cron field %d: %q", i+1, parts[i])
		}
	}
	if c.dow.has(7) {
		c.dow |= 1 // Both 0 and 7 denote Sunday.
	}
	// Two restricted day fields are alternatives. A step such as */2
	// restricts the field, whereas a plain wildcard doesn't.
	restricted := func(s string) bool { return s != "*" && s != "*/1" }
	c.eitherDay = restricted(parts[2]) && restricted(parts[4])
	if c.eitherDay {
		return nil
	}
	first := bits.TrailingZeros64(uint64(c.day))
	for m, days := range [...]int{0, 31, 29, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31} {
		if c.month.has(m) && first <= days {
			return nil
		}
	}
	return errors.New("cron has no possible calendar date")
}

// parseField returns zero for invalid input. A step after a single value
// (e.g. 5/15) spans from that value to the end of the field.
func parseField(text string, low, high int, names []string) field {
	value := func(s string) int {
		if i := slices.Index(names, strings.ToUpper(s)); i >= 0 {
			return low + i
		}
		n, err := strconv.ParseUint(s, 10, 8)
		if err != nil {
			return -1
		}
		return int(n)
	}
	var result field
	for part := range strings.SplitSeq(text, ",") {
		base, stride, stepped := strings.Cut(part, "/")
		step := 1
		if stepped {
			n, err := strconv.ParseUint(stride, 10, 31)
			if err != nil || n == 0 {
				return 0
			}
			step = min(int(n), high+1)
		}
		first, last := low, high
		if base != "*" {
			lo, hi, ranged := strings.Cut(base, "-")
			first = value(lo)
			if ranged {
				last = value(hi)
			} else if !stepped {
				last = first
			}
		}
		if first < low || last > high || last < first {
			return 0
		}
		for n := first; n <= last; n += step {
			result |= 1 << n
		}
	}
	return result
}

// pick returns the nearest allowed value at or beyond n in direction dir,
// or -1 if the clock must carry into the next larger field.
func (f field) pick(n, dir int) int {
	if dir < 0 {
		return bits.Len64(uint64(f)&(1<<(n+1)-1)) - 1
	}
	remaining := uint64(f) & (^uint64(0) << n)
	if remaining == 0 {
		return -1
	}
	return bits.TrailingZeros64(remaining)
}

// wall searches a civil calendar encoded as UTC, so every day has 1440
// minutes. Skip disallowed months and jump directly to matching clock fields.
func (c *calendar) wall(t time.Time, dir int) time.Time {
	for {
		y, m, d := t.Date()
		if !c.month.has(int(m)) {
			if dir > 0 {
				t = time.Date(y, m+1, 1, 0, 0, 0, 0, time.UTC)
			} else {
				t = time.Date(y, m, 0, 23, 59, 0, 0, time.UTC)
			}
			continue
		}
		dom, dow := c.day.has(d), c.dow.has(int(t.Weekday()))
		if dom && dow || c.eitherDay && (dom || dow) {
			hour, minute, _ := t.Clock()
			for h := c.hour.pick(hour, dir); h >= 0; h = c.hour.pick(h+dir, dir) {
				if h != hour {
					minute = 0
					if dir < 0 {
						minute = 59
					}
				}
				if n := c.minute.pick(minute, dir); n >= 0 {
					return time.Date(y, m, d, h, n, 0, 0, time.UTC)
				}
			}
		}
		t = t.Truncate(24 * time.Hour)
		if dir > 0 {
			t = t.Add(24 * time.Hour)
		} else {
			t = t.Add(-time.Minute)
		}
	}
}

// seek is inclusive in either direction. Search each constant-offset span
// separately: a gap contains no instants and both sides of a fold count.
// In particular, never ask time.Date to disambiguate a local clock reading.
func (c *calendar) seek(at time.Time, dir int) time.Time {
	for {
		local := at.In(c.location)
		_, seconds := local.Zone()
		offset := time.Duration(seconds) * time.Second
		wall := at.Add(offset)
		if dir > 0 {
			wall = wall.Add(time.Minute - time.Nanosecond)
		}
		candidate := c.wall(wall.Truncate(time.Minute), dir).Add(-offset)
		start, end := local.ZoneBounds()
		switch {
		case dir > 0 && !end.IsZero() && !candidate.Before(end):
			// Extrapolated zone bounds can end a day early in leap years.
			if !end.After(at) {
				end = time.Date(at.Year()+1, 1, 1, 0, 0, 0, 0, time.UTC)
				if candidate.Before(end) {
					return candidate
				}
			}
			at = end.UTC()
		case dir < 0 && !start.IsZero() && candidate.Before(start):
			at = start.UTC().Add(-time.Nanosecond)
		default:
			return candidate
		}
	}
}
