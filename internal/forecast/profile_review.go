package forecast

import (
	"math"
	"slices"

	"nebula/internal/insights"
)

type Review struct {
	Tested             int   `json:"tested"`
	Eligible           int   `json:"eligible"`
	MedianErrorUs      int64 `json:"medianErrorUs"`
	SuggestedTimeoutUs int64 `json:"suggestedTimeoutUs,omitempty"`
	PreviousUs         int64 `json:"previousUs,omitempty"`
	CurrentUs          int64 `json:"currentUs,omitempty"`
}

// Walk forward over the same bounded history and start-time estimator used
// live. Earlier starts are not enough: overlapping runs are still unknown.
func backtest(wall series) Review {
	r := Review{Eligible: len(wall)}
	var prior [historyLimit]sample
	var errors [historyLimit]int64
	for i, target := range wall {
		n := 0
		for _, v := range wall[i+1:] {
			if v.us <= target.run.started-v.run.started {
				prior[n] = v
				n++
			}
		}
		if n < minEvidence {
			continue
		}
		prediction := series(prior[:n]).estimate(target.run.revision, 0, insights.Placement{})
		errors[r.Tested] = max(prediction.TypicalUs-target.us, target.us-prediction.TypicalUs)
		r.Tested++
	}
	slices.Sort(errors[:r.Tested])
	r.MedianErrorUs = median(errors[:r.Tested])
	return r
}

// Review reports pipeline-wide walk-forward coverage and median absolute
// error. Timeout and revision comparisons refer to the requested revision.
func (p *Profile) Review() Review {
	if p == nil || p.h == nil || len(p.h.wall) == 0 {
		return Review{}
	}
	r := p.h.review
	if e := p.Run(0); e.Samples >= 5 && p.singleTurn() {
		// Give the historical p95 a quarter of its duration in headroom.
		margin := max(1, e.P95Us/4)
		r.SuggestedTimeoutUs = e.P95Us + min(margin, math.MaxInt64-e.P95Us)
	}
	current := p.revision
	if current == "" {
		current = p.h.wall[0].run.revision
	}
	if current == "" {
		return r
	}
	// Compare two actual revisions, never the current one vs. a pool of
	// older code. If inspecting an older revision, skip newer deployments.
	var previous string
	var before, now [historyLimit]int64
	i, j := 0, 0
	for _, v := range p.h.wall {
		rev := v.run.revision
		if rev == current {
			now[i] = v.us
			i++
		} else if i > 0 && rev != "" {
			if previous == "" {
				previous = rev
			}
			if previous == rev {
				before[j] = v.us
				j++
			}
		}
	}
	if i >= minEvidence && j >= minEvidence {
		slices.Sort(now[:i])
		slices.Sort(before[:j])
		r.CurrentUs, r.PreviousUs = median(now[:i]), median(before[:j])
	}
	return r
}
