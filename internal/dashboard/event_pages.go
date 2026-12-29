package dashboard

import (
	"context"
	"slices"
	"sync"
	"time"

	"nebula/internal/runs"
)

const pollInterval = 350 * time.Millisecond

// Every open dashboard watches the latest 50 runs. Share just that journal
// read, for at most one poll. A filtered page or off-page selection has its
// own query. There is no subscriber registry and no background goroutine.
type eventPages struct {
	mu   sync.Mutex
	last *pageRead
}

type pageRead struct {
	revision int64
	catalog  uint64
	scope    *runs.Scope
	until    time.Time
	done     chan struct{}
	page     runs.Page
	err      error
}

func sameScope(a, b *runs.Scope) bool {
	return a == b || a != nil && b != nil &&
		slices.Equal(a.Projects, b.Projects) && slices.Equal(a.Pipelines, b.Pipelines)
}

func (p *eventPages) load(ctx context.Context, service runs.Service, q runs.PageQuery, revision int64, catalog uint64) (runs.Page, error) {
	if q != (runs.PageQuery{Limit: 50, Scope: q.Scope}) {
		return service.Page(ctx, q)
	}

	p.mu.Lock()
	v := p.last
	if v == nil || v.revision != revision || v.catalog != catalog || !sameScope(v.scope, q.Scope) || time.Now().After(v.until) {
		v = &pageRead{revision: revision, catalog: catalog, scope: q.Scope, until: time.Now().Add(pollInterval), done: make(chan struct{})}
		p.last = v
		p.mu.Unlock()
		// Avoid holding the lock across I/O and keep live scheduler state
		// out of the shared page. Closing done publishes both fields.
		v.page, v.err = (runs.Service{Store: service.Store}).Page(ctx, q)
		close(v.done)
		if v.err != nil {
			return runs.Page{}, v.err
		}
	} else {
		p.mu.Unlock()
		select {
		case <-ctx.Done():
			return runs.Page{}, ctx.Err()
		case <-v.done:
		}
		// Another subscriber's cancellation must not close this stream.
		// A heartbeat can expire without a new journal revision.
		if v.err != nil || !v.page.RefreshAt.IsZero() && time.Now().After(v.page.RefreshAt) {
			return service.Page(ctx, q)
		}
	}
	page := v.page
	if service.Live != nil {
		page.Runs = slices.Clone(page.Runs)
		service.ProjectLive(page.Runs)
	}
	return page, nil
}
