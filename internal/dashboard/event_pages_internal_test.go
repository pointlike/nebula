package dashboard

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"nebula/internal/runs"
)

type pageSource struct {
	runs.Store
	read func(context.Context) (runs.Page, error)
}

func (s pageSource) Page(ctx context.Context, _ runs.PageQuery) (runs.Page, error) {
	return s.read(ctx)
}

func TestEventPageLifetime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var p eventPages
		var calls int
		s := runs.Service{Store: pageSource{read: func(ctx context.Context) (runs.Page, error) {
			calls++
			if calls == 1 {
				return runs.Page{RefreshAt: time.Now().Add(time.Millisecond)}, nil
			}
			return runs.Page{}, nil
		}}}
		read := func(revision int64, want int) {
			t.Helper()
			_, err := p.load(t.Context(), s, runs.PageQuery{Limit: 50}, revision, 0)
			if err != nil || calls != want {
				t.Fatalf("got %d reads, want %d: %v", calls, want, err)
			}
		}
		read(1, 1)
		read(1, 1)
		time.Sleep(2 * time.Millisecond) // heartbeat expired before the next poll
		read(1, 2)
		read(2, 3) // log or journal write
		read(2, 3)
		time.Sleep(pollInterval + time.Millisecond)
		read(2, 4)
	})
}

func TestEventPageCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var p eventPages
		first, cancel := context.WithCancel(t.Context())
		defer cancel()
		s := runs.Service{Store: pageSource{read: func(ctx context.Context) (runs.Page, error) {
			if ctx == first {
				<-ctx.Done()
				return runs.Page{}, ctx.Err()
			}
			return runs.Page{Runs: []runs.Summary{{ID: "visible"}}}, nil
		}}}
		subscribe := func(ctx context.Context) {
			page, err := p.load(ctx, s, runs.PageQuery{Limit: 50}, 1, 0)
			if err != ctx.Err() || err == nil && (len(page.Runs) != 1 || page.Runs[0].ID != "visible") {
				t.Errorf("subscriber: %+v, %v (context: %v)", page, err, ctx.Err())
			}
		}
		go subscribe(first)
		synctest.Wait()
		go subscribe(t.Context())
		other, leave := context.WithCancel(t.Context())
		go subscribe(other)
		synctest.Wait()
		leave()
		synctest.Wait()
		cancel()
	})
}
