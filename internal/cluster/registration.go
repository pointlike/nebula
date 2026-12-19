package cluster

import "errors"

var ErrAgentBusy = errors.New("agent must be offline or drained with no outstanding work or receipts")

// LockRegistration runs after the caller has staged its transaction. Keep
// the peer generation and gates stable through commit and publication of
// the new credentials. No DB acquisition or network I/O under this lock.
func (h *Hub) LockRegistration(id, action string) (finish func(committed bool), err error) {
	h.mu.Lock()
	if !h.current() {
		h.mu.Unlock()
		return nil, errors.New("coordinator unavailable")
	}
	p := h.peers[id]
	// A shared-key connection must never be promoted to a named identity.
	retire := action == "move" || action == "revoke"
	if action == "enroll" && p != nil || (retire || action == "enroll") && !h.idle(id) {
		h.mu.Unlock()
		return nil, ErrAgentBusy
	}
	return func(committed bool) {
		defer h.mu.Unlock()
		if !committed || p == nil {
			return
		}
		if retire {
			// Pool is part of the registration fingerprint. Force an idle
			// worker through a fresh handshake, preserving operator holds.
			if p.conn == nil {
				p.disconnected.Stop()
				h.removePeer(p)
				return
			}
			p.retiring = true
			p.conn.stop()
		}
		// Disable is a hard placement gate, not a cancellation. Already
		// authorized work can still report results on the existing link.
		h.applyGate(id)
	}, nil
}
