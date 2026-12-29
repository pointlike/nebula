package orchestration

import (
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"nebula/internal/admin"
)

const (
	DefaultTimeout = 30 * time.Second
	MaxJobs        = 1_000_000
	maxTimeoutMs   = 36500 * 24 * 60 * 60 * 1000
)

// Missing limits mean "inherit". An explicitly provided zero, null (including
// a stringified Infinity/NaN) or fractional value is never a valid default.
type positiveLimit int64

func (v *positiveLimit) UnmarshalJSON(data []byte) error {
	n, err := strconv.ParseInt(string(data), 10, 64)
	if err != nil || n <= 0 || n > maxTimeoutMs {
		return errors.New("invalid pipeline limit")
	}
	*v = positiveLimit(n)
	return nil
}

// Ordinary JS exports can supply their own descriptor without going through
// the SDK. Check the wire values before converting to int or time.Duration.
func (m *Metadata) UnmarshalJSON(data []byte) error {
	return m.decodeJSON(data, false)
}

func (m *Metadata) decodeJSON(data []byte, discovery bool) error {
	type plain Metadata
	fields := struct {
		*plain
		Queue          json.RawMessage `json:"queue"`
		Jobs           positiveLimit   `json:"jobs"`
		TimeoutMs      positiveLimit   `json:"timeoutMs"`
		QueueTimeoutMs positiveLimit   `json:"queueTimeoutMs"`
	}{plain: (*plain)(m)}
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	// Only omission means "inherit" in a new declaration. Older catalog
	// entries may contain invalid names and must remain readable.
	if fields.Queue != nil {
		if err := json.Unmarshal(fields.Queue, &m.Queue); err != nil || discovery && !admin.ValidID(m.Queue) {
			return errors.New("invalid pipeline queue")
		}
	}
	if fields.Jobs > MaxJobs {
		return errors.New("invalid pipeline jobs limit")
	}
	m.Jobs, m.TimeoutMs, m.QueueTimeoutMs = int(fields.Jobs), int64(fields.TimeoutMs), int64(fields.QueueTimeoutMs)
	return nil
}
