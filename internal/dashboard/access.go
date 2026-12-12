package dashboard

import (
	"context"
	"errors"
	"net/http"

	"nebula/internal/runs"
)

// Access is the coordinator's immutable authorization snapshot for a request.
// Lists use sorted grants; exact resources use Check, including for admins.
type Access struct {
	Projects  []string // "*" grants all catalog runs
	Pipelines []string // project/pipeline
	All       bool     // also grants uncataloged history
	Check     func(ctx context.Context, id string) (RunAccess, error)
	Valid     func() bool
}

type RunAccess struct {
	Actor            string `json:"actor"`
	Origin           string `json:"origin"`
	RunAs            string `json:"runAs"`
	CanCancel        bool   `json:"canCancel"`
	CanResume        bool   `json:"canResume"`
	CanReadLogs      bool   `json:"canReadLogs"`
	CanReadPreviews  bool   `json:"canReadPreviews"`
	CanReadArtifacts bool   `json:"canReadArtifacts"`
}

type accessKey struct{}

// WithAccess attaches coordinator permissions. A nil or absent Access denotes
// the standalone inspector, which has full access to its local history.
func WithAccess(ctx context.Context, a *Access) context.Context {
	return context.WithValue(ctx, accessKey{}, a)
}

func access(ctx context.Context) *Access {
	a, _ := ctx.Value(accessKey{}).(*Access)
	return a
}

func (a *Access) valid() bool {
	return a == nil || a.Valid == nil || a.Valid()
}

func (a *Access) scope() *runs.Scope {
	if a == nil || a.All {
		return nil
	}
	return &runs.Scope{Projects: a.Projects, Pipelines: a.Pipelines}
}

func forbidden(w http.ResponseWriter) {
	http.Error(w, "access denied", http.StatusForbidden)
}

func checkRun(w http.ResponseWriter, r *http.Request, id string) (*RunAccess, bool) {
	ctx := r.Context()
	a := access(ctx)
	if a == nil {
		return nil, true
	}
	if a.Check == nil {
		respond(w, nil, runs.ErrNotFound)
		return nil, false
	}
	grant, err := a.Check(ctx, id)
	if err != nil {
		respondRun(w, r, nil, err)
		return nil, false
	}
	if !a.valid() {
		forbidden(w)
		return nil, false
	}
	return &grant, true
}

func respondRun(w http.ResponseWriter, r *http.Request, body any, err error) {
	a := access(r.Context())
	if !a.valid() {
		forbidden(w)
		return
	}
	if err != nil && a != nil && !a.All {
		// Storage and trace validation errors may contain private details.
		if errors.Is(err, runs.ErrNotFound) {
			err = runs.ErrNotFound
		} else {
			err = errors.New("could not access run history")
		}
	}
	respond(w, body, err)
}
