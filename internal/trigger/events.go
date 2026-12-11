package trigger

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"nebula/internal/orchestration"
)

type gitEvent struct {
	Event      string          `json:"event"`
	Repository string          `json:"repository"`
	Branch     string          `json:"branch"`
	Tag        string          `json:"tag"`
	Commit     commit          `json:"commit"`
	Head       commit          `json:"head"`
	Action     string          `json:"action"`
	Body       json.RawMessage `json:"body"`
}
type commit struct {
	SHA string `json:"sha"`
}

// Normalize only the common fields. Keep the authenticated JSON available to
// code-defined filters; HTTP headers and credentials never enter the VM.
func Normalize(provider, kind string, body json.RawMessage) (json.RawMessage, error) {
	if provider == "webhook" {
		return json.Marshal(struct {
			Body json.RawMessage `json:"body"`
		}{body})
	}
	var data struct {
		After, Ref, Action string
		Deleted            bool
		Repository         struct {
			FullName string `json:"full_name"`
		}
		Project struct {
			Path string `json:"path_with_namespace"`
		}
		PR struct {
			Base struct{ Ref string }
			Head commit
		} `json:"pull_request"`
		MR struct {
			Target string              `json:"target_branch"`
			Last   struct{ ID string } `json:"last_commit"`
			Action string
		} `json:"object_attributes"`
	}
	if err := json.Unmarshal(body, &data); err != nil {
		return nil, err
	}
	e := gitEvent{Body: body, Event: "ignored"}
	if provider == "github" {
		e.Repository = data.Repository.FullName
	} else {
		e.Repository = data.Project.Path
	}
	switch provider + ":" + kind {
	case "github:push", "gitlab:Push Hook", "gitlab:Tag Push Hook":
		if !data.Deleted && strings.Trim(data.After, "0") != "" {
			if branch, ok := strings.CutPrefix(data.Ref, "refs/heads/"); ok && branch != "" {
				e.Event, e.Branch = "push", branch
			} else if tag, ok := strings.CutPrefix(data.Ref, "refs/tags/"); ok && tag != "" {
				e.Event, e.Tag = "tag", tag
			}
			e.Commit.SHA = data.After
		}
	case "github:pull_request":
		e.Event, e.Branch, e.Head, e.Action = "pull_request", data.PR.Base.Ref, data.PR.Head, data.Action
	case "gitlab:Merge Request Hook":
		e.Event, e.Branch, e.Head.SHA, e.Action = "pull_request", data.MR.Target, data.MR.Last.ID, data.MR.Action
	}
	if e.Event != "ignored" && (e.Repository == "" || e.Event == "pull_request" && (e.Head.SHA == "" || e.Branch == "")) {
		return nil, errors.New("incomplete Git event")
	}
	return json.Marshal(e)
}

// Match literal segments separated by '*' (also across slashes). No regex or
// recursive wildcard backtracking on provider-supplied branch names.
func matches(patterns []string, value string) bool {
next:
	for _, p := range patterns {
		parts := strings.Split(p, "*")
		if len(parts) == 1 {
			if p == value {
				return true
			}
			continue
		}
		rest, ok := strings.CutPrefix(value, parts[0])
		if !ok {
			continue
		}
		for _, part := range parts[1 : len(parts)-1] {
			_, rest, ok = strings.Cut(rest, part)
			if !ok {
				continue next
			}
		}
		if strings.HasSuffix(rest, parts[len(parts)-1]) {
			return true
		}
	}
	return len(patterns) == 0
}

func (s *Store) Evaluate(ctx context.Context, t Trigger, event json.RawMessage) (json.RawMessage, bool, error) {
	switch t.Kind {
	case "subscription":
		var e Event
		if err := json.Unmarshal(event, &e); err != nil {
			return nil, false, err
		}
		if t.Event != e.Type {
			return nil, false, nil
		}
		if !t.Dynamic && len(t.Input) == 0 {
			return e.Data, true, nil
		}
	case "completion":
		var e struct{ Run struct{ Status string } }
		if err := json.Unmarshal(event, &e); err != nil {
			return nil, false, err
		}
		switch e.Run.Status {
		case "passed":
		case "failed", "canceled":
			if t.Event == "success" {
				return nil, false, nil
			}
		default:
			return nil, false, errors.New("expected a completion event with run.status")
		}
	case "github", "gitlab":
		var e gitEvent
		if err := json.Unmarshal(event, &e); err != nil {
			return nil, false, err
		}
		if e.Event != "" && t.Event != e.Event || t.Repository != "" && t.Repository != e.Repository || !matches(t.Branches, e.Branch) || !matches(t.Tags, e.Tag) {
			return nil, false, nil
		}
	case "webhook":
		if !t.Dynamic && len(t.Input) == 0 {
			var e struct{ Body json.RawMessage }
			if err := json.Unmarshal(event, &e); err != nil {
				return nil, false, err
			}
			return e.Body, true, nil
		}
	}
	if !t.Dynamic {
		return t.Input, true, nil
	}
	config, err := s.program(ctx, t.config)
	if err != nil {
		return nil, false, err
	}
	return config.EvaluateTrigger(ctx, t.Name, event)
}

func (s *Store) program(ctx context.Context, key string) (orchestration.Snapshot, error) {
	var config orchestration.Snapshot
	var program, spec []byte
	var digest string
	err := s.db.QueryRowContext(ctx, `SELECT p.code,p.hash,c.spec FROM trigger_configs c
		JOIN trigger_programs p ON c.program=p.hash WHERE c.hash=?`, key).Scan(&program, &digest, &spec)
	if err != nil {
		return config, err
	}
	if hash(program) != digest || hash(append(spec, digest...)) != key {
		return config, errors.New("corrupt trigger program")
	}
	err = json.Unmarshal(program, &config)
	return config, err
}
