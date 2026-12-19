package catalog

import (
	"fmt"
	"runtime"
	"slices"
	"time"

	"nebula/internal/admin"
	"nebula/internal/orchestration"
)

// Setting records the winning request before and after the applicable limits.
// Sources and constraints belong to the admission, not to today's settings.
type Setting[T any] struct {
	Requested   T        `json:"requested"`
	Effective   T        `json:"effective"`
	Source      string   `json:"source"`
	Constraints []string `json:"constraints,omitempty"`
}

// Configuration is the private, input-free record used by the inspector.
// It is never decoded as part of a launch request.
type Configuration struct {
	Run             string          `json:"run,omitempty"`
	Scope           string          `json:"scope,omitempty"`
	Revision        string          `json:"revision,omitempty"`
	Version         int64           `json:"version"`
	PipelineVersion int64           `json:"pipelineVersion,omitempty"`
	Queue           Setting[string] `json:"queue"`
	Priority        Setting[string] `json:"priority"`
	Jobs            Setting[int]    `json:"jobs"`
	TimeoutMs       Setting[int64]  `json:"timeoutMs"`
	Identity        Setting[string] `json:"identity"`
	Origin          string          `json:"origin,omitempty"`
	Blocked         string          `json:"blocked,omitempty"`
}

func selectSetting[T comparable](value T, source string, inherited Setting[T]) Setting[T] {
	var zero T
	if value == zero {
		return inherited
	}
	return Setting[T]{Requested: value, Effective: value, Source: source}
}

func selector(request, source, operator, definition, project, system, fallback string) Setting[string] {
	s := selectSetting(fallback, "built-in", Setting[string]{})
	s = selectSetting(system, "system default", s)
	s = selectSetting(project, "project default", s)
	s = selectSetting(definition, "pipeline definition", s)
	s = selectSetting(operator, "pipeline settings", s)
	return selectSetting(request, source, s)
}

// Launch duration settings have already passed admin validation.
func duration(value string) time.Duration {
	d, _ := time.ParseDuration(value)
	return d
}

func (s *Configuration) limitJobs(maxJobs int, source string) {
	if maxJobs > 0 {
		s.Jobs.Constraints = append(s.Jobs.Constraints, fmt.Sprintf("%s maximum: %d", source, maxJobs))
		s.Jobs.Effective = min(s.Jobs.Effective, maxJobs)
	}
}

// Resolve uses the same inputs for a preview and a real admission. Always
// start with the original request: Prepare can precede a policy change.
func (l *Launch) Resolve(state *admin.State, ceiling time.Duration, source string) Configuration {
	var system admin.Settings
	var project admin.Project
	var c Configuration
	if state != nil {
		c.Version = state.Version
		if state.Config.Settings != nil {
			system = *state.Config.Settings
		}
		project = state.Config.Projects[l.project]
	}
	request, settings, m := l.request, l.settings, l.metadata
	c.PipelineVersion = settings.Version
	c.Queue = selector(request.Queue, source, settings.Queue, m.Queue, project.DefaultQueue, system.DefaultQueue, "default")
	c.Priority = selector(request.Priority, source, settings.Priority, m.Priority, project.DefaultPriority, system.DefaultPriority, "normal")
	if len(project.AllowedQueues) > 0 {
		c.Queue.Constraints = append(c.Queue.Constraints, "project queue allowlist")
		if !slices.Contains(project.AllowedQueues, c.Queue.Effective) {
			c.Blocked = fmt.Sprintf("queue %q is not allowed for this project", c.Queue.Effective)
		}
	}
	if state != nil {
		if q, ok := state.Config.Queues[c.Queue.Effective]; !ok && c.Queue.Effective != "default" {
			c.Blocked = fmt.Sprintf("unknown queue %q", c.Queue.Effective)
		} else if q.Archived {
			c.Blocked = fmt.Sprintf("queue %q is archived", c.Queue.Effective)
		}
	}
	switch c.Priority.Effective {
	case "critical", "high", "normal", "low", "idle":
	default:
		c.Blocked = "invalid priority"
	}
	if settings.State != "" && settings.State != "active" {
		c.Blocked = ErrDisabled.Error()
	}

	c.Jobs = selectSetting(max(2, runtime.GOMAXPROCS(0)), "automatic", Setting[int]{})
	c.Jobs = selectSetting(m.Jobs, "pipeline definition", c.Jobs)
	c.Jobs = selectSetting(request.Jobs, source, c.Jobs)
	c.limitJobs(system.MaxParallelism, "system")
	c.limitJobs(project.Limits.MaxParallelism, "project")

	timeout := selectSetting(ceiling, "coordinator", Setting[time.Duration]{})
	if l.raw && l.Program.ChildDepth == 0 {
		timeout = selectSetting(orchestration.DefaultTimeout, "built-in", timeout)
	}
	timeout = selectSetting(duration(system.DefaultTimeout), "system default", timeout)
	timeout = selectSetting(time.Duration(m.TimeoutMs)*time.Millisecond, "pipeline definition", timeout)
	timeout = selectSetting(l.requestTimeout, source, timeout)
	for _, limit := range []struct {
		source string
		value  time.Duration
	}{{"system", duration(system.MaxTimeout)}, {"project", duration(project.Limits.MaxTimeout)}} {
		if limit.value > 0 {
			timeout.Effective = min(timeout.Effective, limit.value)
			c.TimeoutMs.Constraints = append(c.TimeoutMs.Constraints, limit.source+" maximum: "+limit.value.String())
		}
	}
	// Portable submissions keep their original turn budget for reruns.
	// The coordinator's hard ceiling applies to every execution context.
	effective := min(timeout.Effective, ceiling)
	c.TimeoutMs.Constraints = append(c.TimeoutMs.Constraints, "coordinator maximum: "+ceiling.String())
	c.TimeoutMs.Requested, c.TimeoutMs.Effective, c.TimeoutMs.Source = timeout.Requested.Milliseconds(), effective.Milliseconds(), timeout.Source

	l.Program.Queue, l.Program.Priority = c.Queue.Effective, c.Priority.Effective
	l.Program.Jobs, l.Program.Timeout = c.Jobs.Effective, effective
	if l.raw {
		l.Program.Timeout = timeout.Effective
	}
	return c
}

// Submission represents a raw root or a child, whose launch budget already
// includes any tighter limits inherited from the parent.
func Submission(s orchestration.Snapshot, project string) *Launch {
	return &Launch{Program: s, project: project, raw: true, requestTimeout: s.Timeout,
		request: Parameters{Queue: s.Queue, Priority: s.Priority, Jobs: s.Jobs}}
}
