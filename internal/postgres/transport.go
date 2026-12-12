package postgres

import (
	"context"
	"net"
	"sync/atomic"
	"time"
)

// Server timeouts and pq's out-of-band query cancellation can't wake a
// socket stalled by a network partition. Limit inactivity, not the lifetime
// of pooled connections or of a streaming result.
type dialer struct{ idle time.Duration }

func (d dialer) Dial(network, address string) (net.Conn, error) {
	return d.DialContext(context.Background(), network, address)
}

func (d dialer) DialTimeout(network, address string, timeout time.Duration) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return d.DialContext(ctx, network, address)
}

func (d dialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	var nd net.Dialer
	c, err := nd.DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	return &socket{Conn: c, idle: d.idle}, nil
}

type socket struct {
	net.Conn
	idle  time.Duration
	ready atomic.Bool
}

// pq sets an absolute connect/handshake deadline and clears it on success.
// Keep that deadline intact, including on pq's cancellation connections.
func (s *socket) SetDeadline(t time.Time) error {
	s.ready.Store(t.IsZero())
	return s.Conn.SetDeadline(t)
}

func (s *socket) Read(p []byte) (int, error) {
	if s.ready.Load() {
		if err := s.Conn.SetReadDeadline(time.Now().Add(s.idle)); err != nil {
			return 0, err
		}
	}
	return s.Conn.Read(p)
}

func (s *socket) Write(p []byte) (int, error) {
	if s.ready.Load() {
		if err := s.Conn.SetWriteDeadline(time.Now().Add(s.idle)); err != nil {
			return 0, err
		}
	}
	return s.Conn.Write(p)
}
