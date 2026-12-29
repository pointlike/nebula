// Package runs provides the application API shared by the CLI and dashboard.
package runs

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"nebula/internal/engine"
)

var ErrNotFound = errors.New("run not found")

// The journal is authoritative. Heartbeats and console output are separate
// so losing an update cannot affect recovery or claim a dispatch.
type Store interface {
	engine.History
	InspectEvents(context.Context, string, bool) ([]engine.Event, error)
	LaunchFailure(context.Context, string) (Detail, error)
	List(context.Context) ([]Summary, error)
	Revision(context.Context) (int64, error)
	Activity(context.Context, string) (Activity, error)
	Heartbeat(context.Context, string, []Progress) (bool, error)
	CancelRequested(context.Context, string) (bool, error)
	RequestCancel(context.Context, string, int64) (bool, error)
	AppendLogs(context.Context, string, []Log) error
	Logs(context.Context, string, int64) (LogPage, error)
	AttemptOutput(context.Context, string, int, int) (Output, error)
}

type Service struct {
	Store Store
	// Live is available on the coordinator. Only ask about visible run IDs.
	Live func([]string) map[string]Execution
	// Progress supplies newer observations for an inspected run only.
	Progress func(string) []Progress
}

type Summary struct {
	Execution
	Project   string `json:"project,omitempty"`
	Pipeline  string `json:"pipeline,omitempty"`
	Revision  string `json:"revision,omitempty"`
	Source    string `json:"source,omitempty"` // Safe launch label for a single pipeline.
	WakeAt    int64  `json:"wakeAt,omitempty"`
	ID        string `json:"id"`
	Name      string `json:"name"`
	Status    string `json:"status"`
	StartedAt int64  `json:"startedAt,omitempty"`
	EndedAt   int64  `json:"endedAt,omitempty"`
	Version   int    `json:"version"`
	LogCursor int64  `json:"logCursor"`
	Heartbeat int64  `json:"heartbeat,omitempty"`
	Canceling bool   `json:"canceling,omitempty"`

	// Isolated step reruns appear in global history but aren't catalog launches.
	Diagnostic bool `json:"diagnostic,omitempty"`
}

// PageQuery requires a positive limit. Pages are newest first, breaking ties
// by descending run ID. Before is exclusive.
type PageQuery struct {
	Limit              int
	Before             *Cursor
	Scope              *Scope
	Project, Pipeline  string
	ID, Search, Status string
	Phase              string
	History            bool // A pipeline filter still includes its children.
	Source, Revision   string
	Since              int64 // Inclusive Unix microseconds; zero means unset.
}

// ForPipeline distinguishes a single catalog pipeline from broader history
// searches, including those restricted by an access grant.
func (q PageQuery) ForPipeline() bool {
	return !q.History && q.Project != "" && q.Pipeline != ""
}

// Scope restricts history to catalog runs. Both lists are sorted; pipelines
// are qualified as project/pipeline. A nil scope also includes standalone runs.
type Scope struct {
	Projects, Pipelines []string
}

func (s *Scope) AllCatalog() bool {
	return len(s.Projects) > 0 && s.Projects[0] == "*"
}

func (s *Scope) allows(project, pipeline string) bool {
	if s == nil {
		return true
	}
	if project == "" || pipeline == "" {
		return false
	}
	if _, ok := slices.BinarySearch(s.Projects, project); ok || s.AllCatalog() {
		return true
	}
	_, ok := slices.BinarySearch(s.Pipelines, project+"/"+pipeline)
	return ok
}

type Cursor struct {
	StartedAt int64  `json:"startedAt"`
	ID        string `json:"id"`
}

type Page struct {
	Runs []Summary `json:"runs"`
	Next *Cursor   `json:"next,omitempty"`
	// Earliest heartbeat expiry that can change this page without a write.
	RefreshAt time.Time `json:"-"`
}

type Progress struct {
	Attempt int       `json:"attempt,omitempty"`
	ID      engine.ID `json:"id"`
	Status  string    `json:"status"`
	engine.Timing
	Sample *engine.Progress `json:"progress,omitempty"`
}

type Activity struct {
	At       int64
	Progress []Progress
}

type Log struct {
	Attempt int       `json:"attempt,omitempty"`
	ID      engine.ID `json:"id"`
	At      int64     `json:"at"`
	Stream  string    `json:"stream"`
	Text    string    `json:"text"`
}

type LogPage struct {
	Cursor int64 `json:"cursor"`
	Logs   []Log `json:"logs"`
}

type Output struct {
	Logs      []Log `json:"logs"`
	Truncated bool  `json:"truncated"`
}

type Detail struct {
	engine.Trace
	Execution
	Version int                  `json:"-"`
	Values  map[engine.ID]Values `json:"values,omitempty"`
}

type Values struct {
	OutputHash string          `json:"outputHash,omitempty"`
	InputHash  string          `json:"inputHash"`
	Input      json.RawMessage `json:"input,omitempty"`
	Output     json.RawMessage `json:"output,omitempty"`
	Size       int             `json:"size,omitempty"`
}

const staleAfter = 5 * time.Second

// InterruptionCutoff is the exclusive heartbeat cutoff for live history queries.
func InterruptionCutoff() int64 {
	return time.Now().Add(-staleAfter).UnixMicro()
}

// Interrupted is a display hint for an unfinished run, never an execution grant.
func (a Activity) Interrupted(startedAt int64) bool {
	return max(startedAt, a.At) < InterruptionCutoff()
}

func (s Service) List(ctx context.Context) ([]Summary, error) {
	list, err := s.Store.List(ctx)
	cutoff := InterruptionCutoff()
	for i := range list {
		list[i].markInterrupted(cutoff)
	}
	s.ProjectLive(list)
	return list, err
}

func (r *Summary) markInterrupted(cutoff int64) {
	if r.Status == "running" && max(r.StartedAt, r.Heartbeat) < cutoff {
		r.Status = "interrupted"
	}
}

func (s Service) Page(ctx context.Context, q PageQuery) (Page, error) {
	switch q.Phase {
	case "":
	case "queued", "running", "waiting":
		return s.phasePage(ctx, q)
	default:
		q.Status = q.Phase // terminal and interrupted phases are journal statuses
	}
	page, err := s.page(ctx, q)
	if err == nil {
		s.ProjectLive(page.Runs)
	}
	return page, err
}

func (s Service) page(ctx context.Context, q PageQuery) (Page, error) {
	if store, ok := s.Store.(interface {
		Page(context.Context, PageQuery) (Page, error)
	}); ok {
		return store.Page(ctx, q)
	}
	return q.Collect(func(visit func(Summary) bool) error {
		list, err := s.Store.List(ctx)
		for _, run := range list {
			if !visit(run) {
				break
			}
		}
		return err
	})
}

// Collect consumes ordered summaries until one more match proves there's a
// next page. Stores can push indexed predicates into their scan; display
// status and Unicode substring matching are shared with the List fallback.
func (q PageQuery) Collect(scan func(visit func(Summary) bool) error) (Page, error) {
	if q.Limit < 1 {
		return Page{}, errors.New("page limit must be positive")
	}
	page := Page{Runs: make([]Summary, 0, min(q.Limit, 256))}
	cutoff := InterruptionCutoff()
	search := strings.ToLower(strings.TrimSpace(q.Search))
	revision := strings.ToLower(q.Revision)
	pipeline := q.ForPipeline()
	err := scan(func(run Summary) bool {
		if q.Since != 0 && run.StartedAt < q.Since {
			return false // All remaining starts are older.
		}
		if c := q.Before; c != nil && (run.StartedAt > c.StartedAt || run.StartedAt == c.StartedAt && run.ID >= c.ID) {
			return true
		}
		if q.ID != "" && q.ID != run.ID || q.Project != "" && q.Project != run.Project ||
			q.Pipeline != "" && q.Pipeline != run.Pipeline || !q.Scope.allows(run.Project, run.Pipeline) {
			return true
		}
		if q.Source != "" && run.Source != q.Source ||
			revision != "" && !strings.HasPrefix(strings.ToLower(run.Revision), revision) {
			return true
		}
		// Children and diagnostics remain available by ID and in history.
		if !pipeline {
			run.Source = ""
		} else if q.ID == "" && (run.Diagnostic || engine.IsChildID(run.ID)) {
			return true
		}
		if search != "" {
			text := run.ID + " " + run.Name + " " + run.Project + "/" + run.Pipeline
			if pipeline {
				text += " " + run.Revision + " " + run.Source
			}
			if !strings.Contains(strings.ToLower(text), search) {
				return true
			}
		}
		run.markInterrupted(cutoff)
		if run.Status == "running" && (q.Status == "" || q.Status == "active" || q.Status == "running" || q.Status == "interrupted") {
			expiry := time.UnixMicro(max(run.StartedAt, run.Heartbeat)).Add(staleAfter)
			if page.RefreshAt.IsZero() || expiry.Before(page.RefreshAt) {
				page.RefreshAt = expiry
			}
		}
		if q.Status == "active" {
			if run.Status != "running" && run.Status != "waiting" {
				return true
			}
		} else if q.Status != "" && q.Status != run.Status {
			return true
		}
		if len(page.Runs) == q.Limit {
			last := page.Runs[q.Limit-1]
			page.Next = &Cursor{StartedAt: last.StartedAt, ID: last.ID}
			return false
		}
		page.Runs = append(page.Runs, run)
		return true
	})
	if err != nil {
		return Page{}, err
	}
	return page, nil
}

func (s Service) Cancel(ctx context.Context, id string) (bool, error) {
	return s.Store.RequestCancel(ctx, id, InterruptionCutoff())
}

func (s Service) Inspect(ctx context.Context, id string, values bool) (Detail, error) {
	return s.inspect(ctx, id, values, 0, 0)
}

// InspectWindow still validates the whole trace. Only build the payload map
// for the requested range; callers can compute totals before slicing Nodes.
func (s Service) InspectWindow(ctx context.Context, id string, offset, limit int) (Detail, error) {
	return s.inspect(ctx, id, true, offset, limit)
}

func (s Service) inspect(ctx context.Context, id string, values bool, offset, limit int) (Detail, error) {
	var events []engine.Event
	var err error
	if store, ok := s.Store.(interface {
		InspectWindowEvents(context.Context, string, int, int) ([]engine.Event, error)
	}); ok && limit != 0 {
		events, err = store.InspectWindowEvents(ctx, id, offset, limit)
	} else {
		events, err = s.Store.InspectEvents(ctx, id, values)
	}
	if err != nil {
		return Detail{}, err
	}
	if len(events) == 0 {
		return s.Store.LaunchFailure(ctx, id)
	}
	trace, err := engine.Inspect(events)
	if err != nil {
		return Detail{}, err
	}
	if trace.Status == "running" {
		live, err := s.Store.Activity(ctx, id)
		if err != nil {
			return Detail{}, err
		}
		if live.Interrupted(trace.StartedAt) {
			trace.Status = "interrupted"
		} else {
			if s.Progress != nil {
				applyProgress(trace.Nodes, s.Progress(id))
			}
			applyProgress(trace.Nodes, live.Progress)
		}
	}
	detail := Detail{Trace: trace, Version: len(events)}
	detail.Execution = s.execution(id, &detail.Trace)
	if values {
		visible := func(id engine.ID) bool {
			return limit == 0 || int(id) > offset && int(id)-offset <= limit
		}
		// Reserve at most one entry per visible invocation. Steps and children
		// have inputs; pipelines, joins and other waits don't.
		size := 0
		for i := range events {
			e := &events[i]
			size += len(e.Attempts) + len(e.Reused) + len(e.Children)
			if limit > 0 && size >= limit {
				size = limit
				break
			}
		}
		detail.Values = make(map[engine.ID]Values, min(size, max(0, len(trace.Nodes)-offset)))
		for i := range events {
			e := &events[i]
			for _, child := range e.Children {
				if visible(child.Invocation) {
					detail.Values[child.Invocation] = Values{InputHash: child.InputHash}
				}
			}
			for _, a := range e.StepCommands() {
				if a.Number == 1 && visible(a.Invocation) {
					detail.Values[a.Invocation] = Values{InputHash: a.InputHash, Input: a.Input}
				}
			}
			for j := range e.Results {
				result := &e.Results[j]
				if !visible(result.Invocation) {
					continue
				}
				v := detail.Values[result.Invocation]
				v.Size = len(result.Output)
				if result.Error == "" && result.Checkpoint != nil {
					v.OutputHash, v.Size = result.Checkpoint.Hash, result.Checkpoint.Size
				}
				if v.Size <= engine.PreviewLimit {
					v.Output = result.Output
				}
				detail.Values[result.Invocation] = v
			}
		}
	}
	return detail, nil
}

// Never overwrite an authoritative completion with a stale heartbeat.
func applyProgress(nodes []engine.Node, updates []Progress) {
	for _, update := range updates {
		if update.ID < 1 || int(update.ID) > len(nodes) {
			continue
		}
		n := &nodes[update.ID-1]
		p := update.Sample
		if p != nil && (!p.Valid() || p.At <= 0 || p.At < update.StartedAt) {
			p = nil
		}
		// Pipeline progress is independent of physical execution. Preserve
		// pending status and never synthesize an attempt, timing or queue.
		if n.Kind == "pipeline" {
			if n.Status == "pending" && update.Attempt == 0 && n.Progress == nil {
				n.Progress = p
			}
			continue
		}
		if n.Status != engine.Dispatched || update.Attempt != n.Attempts {
			continue
		}
		n.Timing, n.Status = &update.Timing, update.Status
		if n.Status == "running" && n.EndedAt == 0 {
			n.Progress = p
		}
		n.QueueUs = max(0, n.StartedAt-n.QueuedAt)
		n.DurationUs = max(0, n.EndedAt-n.StartedAt)
	}
}
