package main

import "nebula/internal/runs"

func (c *coordinator) runService() runs.Service {
	return runs.Service{Store: c.store, Live: c.execution, Progress: c.progress}
}

func (c *coordinator) progress(id string) []runs.Progress {
	c.mu.Lock()
	r := c.live[id]
	if r == nil || r.progress == nil {
		c.mu.Unlock()
		return nil
	}
	snapshot := r.progress
	c.mu.Unlock()
	return snapshot.Snapshot()
}

// The pipeline gate precedes worker admission, so it has no scheduler
// tickets. Never include a group name, worker identity or raw placement text.
func (c *coordinator) execution(ids []string) map[string]runs.Execution {
	activity := c.scheduler.Activities(ids)
	if len(activity) == 0 {
		return nil
	}
	out := make(map[string]runs.Execution, len(activity))
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, a := range activity {
		r := c.live[id]
		if r == nil || r.Status == "superseded" {
			continue
		}
		e := runs.Project(a)
		if r.Status == "queued" {
			e = runs.Execution{Phase: "queued", Reason: "run_group"}
			if r.resume {
				e.Phase = "waiting"
			}
		}
		out[id] = e
	}
	return out
}
