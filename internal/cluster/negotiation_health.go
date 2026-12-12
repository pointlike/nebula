package cluster

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"
)

type agentHealth struct {
	Ready       bool   `json:"ready"`
	Problem     string `json:"problem,omitempty"`
	Receipts    int    `json:"receipts"`
	CertExpires int64  `json:"certExpires,omitempty"`
}

const (
	stateProblem   = "agent state directory unavailable"
	spoolProblem   = "receipt spool unavailable"
	certProblem    = "agent certificate expired"
	staleProblem   = "agent health check overdue"
	invalidProblem = "invalid agent health report"
)

// Health is advisory. Malformed samples must neither break a receipt nor
// forward arbitrary agent-supplied strings to the operator.
func (h *agentHealth) UnmarshalJSON(data []byte) error {
	type sample agentHealth
	s := sample{Receipts: -1} // an omitted count is not an empty spool
	if len(data) <= 512 && json.Unmarshal(data, &s) == nil && s.Receipts >= 0 && s.CertExpires >= 0 &&
		s.Ready == (s.Problem == "") {
		switch s.Problem {
		case "", stateProblem, spoolProblem, certProblem, staleProblem:
			*h = agentHealth(s)
			return nil
		}
	}
	*h = agentHealth{Problem: invalidProblem}
	return nil
}

// The CLI supplies one static client certificate. Never invoke a dynamic
// certificate provider or read the original key files for diagnostics.
func certExpiry(client *http.Client) int64 {
	t, ok := client.Transport.(*http.Transport)
	if !ok || t.TLSClientConfig == nil || len(t.TLSClientConfig.Certificates) != 1 {
		return 0
	}
	pair := t.TLSClientConfig.Certificates[0]
	leaf := pair.Leaf
	if leaf == nil && len(pair.Certificate) > 0 {
		leaf, _ = x509.ParseCertificate(pair.Certificate[0])
	}
	if leaf == nil {
		return 0
	}
	return leaf.NotAfter.UnixMicro()
}

type healthSample struct {
	agentHealth
	checked time.Time
}

// One probe per agent, independent of the socket writer and job locks.
// The replay pass seeds the count; no directory walk on a heartbeat.
type healthMonitor struct {
	latest   atomic.Pointer[healthSample]
	receipts atomic.Int64
}

func (m *healthMonitor) start(ctx context.Context, dir string, expires int64) {
	m.check(dir, expires)
	go func() {
		tick := time.NewTicker(heartbeat)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				m.check(dir, expires)
			}
		}
	}()
}

func (m *healthMonitor) check(dir string, expires int64) {
	h := &healthSample{checked: time.Now()}
	h.CertExpires = expires
	switch {
	case !writableDir(dir):
		h.Problem = stateProblem
	case !writableDir(filepath.Join(dir, "receipts")):
		h.Problem = spoolProblem
	case expires > 0 && expires <= h.checked.UnixMicro():
		h.Problem = certProblem
	default:
		h.Ready = true
	}
	m.latest.Store(h)
}

// Probe actual creation and a small write (permissions alone miss a full or
// read-only mount). No fsync, no receipt names and no command data.
func writableDir(dir string) bool {
	f, err := os.CreateTemp(dir, ".health-")
	if err != nil {
		return false
	}
	_, err = f.Write([]byte{0})
	return errors.Join(err, f.Close(), os.Remove(f.Name())) == nil
}

// A real write or removal failure stops new offers immediately, until
// another successful probe. Running jobs and receipt replay stay live.
func (m *healthMonitor) spoolFailed() {
	if s := m.latest.Load(); s != nil {
		h := *s
		h.Ready, h.Problem = false, spoolProblem
		m.latest.Store(&h)
	}
}

func (m *healthMonitor) report() agentHealth {
	s := m.latest.Load()
	if s == nil {
		return agentHealth{Problem: staleProblem}
	}
	h := s.agentHealth
	if time.Since(s.checked) > 3*heartbeat {
		h.Ready, h.Problem = false, staleProblem
	}
	h.Receipts = int(m.receipts.Load())
	return h
}
