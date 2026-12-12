package cluster

import "net/http"

func (a *Agent) client() *http.Client {
	if a.Client == nil {
		return agentClient
	}
	return a.Client
}

// Recovering counts unresolved tokens, including those still waiting for
// their orchestration turn. Never export the tokens themselves.
func (h *Hub) Recovering() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.missing)
}
