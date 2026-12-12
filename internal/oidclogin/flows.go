package oidclogin

import (
	"container/list"
	"crypto/rand"
	"crypto/subtle"
	"sync"
	"time"

	"golang.org/x/oauth2"
)

const (
	flowTTL  = 5 * time.Minute
	maxFlows = 1024
)

type flow struct {
	state, binding, nonce, verifier string
	expires                         time.Time
}

// All flows have the same lifetime. Keep them in creation order so an
// unauthenticated login request never needs to scan the map or start a timer.
type flows struct {
	mu      sync.Mutex
	byState map[string]*list.Element
	order   list.List
}

func (s *flows) begin() flow {
	f := flow{state: rand.Text(), binding: rand.Text(), nonce: rand.Text(), verifier: oauth2.GenerateVerifier()}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.byState == nil {
		s.byState = make(map[string]*list.Element)
	}
	now := time.Now()
	for s.order.Len() > 0 {
		oldest := s.order.Front()
		entry := oldest.Value.(flow)
		if s.order.Len() < maxFlows && now.Before(entry.expires) {
			break
		}
		delete(s.byState, entry.state)
		s.order.Remove(oldest)
	}
	f.expires = now.Add(flowTTL)
	s.byState[f.state] = s.order.PushBack(f)
	return f
}

// Consume a matching flow before any network I/O, even on provider denial.
func (s *flows) take(state, binding string) (flow, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.byState[state]
	if e == nil {
		return flow{}, false
	}
	f := e.Value.(flow)
	if subtle.ConstantTimeCompare([]byte(binding), []byte(f.binding)) != 1 {
		return flow{}, false
	}
	delete(s.byState, state)
	s.order.Remove(e)
	return f, time.Now().Before(f.expires)
}
