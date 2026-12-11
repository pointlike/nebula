package insights

import "nebula/internal/engine"

type Comparison struct {
	Baseline  Analysis    `json:"baseline"`
	Candidate Analysis    `json:"candidate"`
	Steps     []StepDelta `json:"steps"`
}

type StepDelta struct {
	Name        string    `json:"name"`
	Occurrence  int       `json:"occurrence"`
	BaselineID  engine.ID `json:"baselineId,omitempty"`
	CandidateID engine.ID `json:"candidateId,omitempty"`
	BaselineUs  int64     `json:"baselineUs"`
	CandidateUs int64     `json:"candidateUs"`
}

// Match by qualified name and occurrence in first-demand order. IDs alone
// shift when a revision adds or removes an unrelated invocation.
func compare(baseline, candidate Analysis) Comparison {
	c := Comparison{Baseline: baseline, Candidate: candidate, Steps: []StepDelta{}}
	indices := make(map[string][]int)
	for _, step := range baseline.Steps {
		list := indices[step.Name]
		indices[step.Name] = append(list, len(c.Steps))
		c.Steps = append(c.Steps, StepDelta{
			Name: step.Name, Occurrence: len(list) + 1, BaselineID: step.ID, BaselineUs: step.DurationUs,
		})
	}
	seen := make(map[string]int)
	for _, step := range candidate.Steps {
		index := seen[step.Name]
		seen[step.Name]++
		if list := indices[step.Name]; index < len(list) {
			d := &c.Steps[list[index]]
			d.CandidateID, d.CandidateUs = step.ID, step.DurationUs
		} else {
			c.Steps = append(c.Steps, StepDelta{
				Name: step.Name, Occurrence: index + 1, CandidateID: step.ID, CandidateUs: step.DurationUs,
			})
		}
	}
	return c
}
