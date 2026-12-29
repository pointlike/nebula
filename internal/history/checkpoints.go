package history

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"

	"nebula/internal/engine"
)

type payloads struct {
	inputs     []byte
	checkpoint []byte
	preview    []byte
	children   []engine.Result // child delivery with the checkpoint hashes computed below
}

// Previews are optional and disposable. Preserve the exact bytes (including
// JSON whitespace) so inspection can verify them against the journal.
type previews struct {
	Inputs  [][]byte `json:"inputs,omitempty"`
	Results [][]byte `json:"results,omitempty"`
	Failure []byte   `json:"failure,omitempty"`
}

func hexDigest(b []byte) (buf [sha256.Size * 2]byte) {
	sum := sha256.Sum256(b)
	hex.Encode(buf[:], sum[:])
	return buf
}

func hash(b []byte) string {
	buf := hexDigest(b)
	return string(buf[:])
}

// Compare directly so preview checks don't allocate a digest string.
func matchesHash(b []byte, want string) bool {
	buf := hexDigest(b)
	return string(buf[:]) == want
}

// One row per delivery, even for wide fan-outs. Each result already
// records its exact size, so the checkpoint is just the original bytes in
// delivery order, followed by any terminal error. Never mutate the live event.
func split(e engine.Event) ([]byte, payloads, error) {
	var values payloads
	if e.Kind == engine.ChildCompleted {
		if len(e.Results) == 0 || e.Failure != "" || e.FailureHash != "" || len(e.Attempts) != 0 {
			return nil, payloads{}, fmt.Errorf("invalid child delivery")
		}
		// Child payloads are private, even with step previews enabled.
		e.Private = true
	}
	if e.Kind == engine.Started && len(e.ResumeData) > 0 {
		e.StartHash = hash(e.ResumeData)
		values.checkpoint = e.ResumeData
		body, err := json.Marshal(e)
		return body, values, err
	}
	if e.Kind == engine.Signaled || e.Signal != nil {
		// A receipt is always private, even with step previews enabled.
		// SignalResolution.Data is omitted from the public event by design.
		r := e.Signal
		if e.Kind != engine.Signaled || r == nil || r.Invocation <= 0 ||
			len(e.Results) != 0 || len(e.Attempts) != 0 || e.Failure != "" || e.FailureHash != "" {
			return nil, payloads{}, ErrSignalInvalid
		}
		if r.ReceivedAt == 0 {
			if r.Data != nil || r.Digest != "" {
				return nil, payloads{}, ErrSignalInvalid
			}
		} else {
			if len(r.Data) == 0 || hash(r.Data) != r.Digest {
				return nil, payloads{}, ErrSignalInvalid
			}
			values.checkpoint = r.Data
		}
		body, err := json.Marshal(e)
		return body, values, err
	}
	values.inputs = commandInputs(&e)
	var preview previews
	if !e.Private {
		for i, a := range e.StepCommands() {
			if len(a.Input) > 0 && len(a.Input) <= engine.PreviewLimit {
				if preview.Inputs == nil {
					preview.Inputs = make([][]byte, len(e.Attempts)+len(e.Reused))
				}
				preview.Inputs[i] = a.Input
			}
		}
	}
	parts := make([][]byte, 0, len(e.Results))
	e.Results = slices.Clone(e.Results)
	for i := range e.Results {
		r := &e.Results[i]
		if e.Kind == engine.ChildCompleted && (r.Invocation <= 0 || r.Attempt != 0 || r.RetryAt != 0 || r.Error != "" && r.Output != nil) {
			return nil, payloads{}, fmt.Errorf("invocation %d: invalid child result", r.Invocation)
		}
		b := []byte(r.Output)
		if r.Error != "" {
			b = []byte(r.Error)
			if e.Kind == engine.ChildCompleted {
				r.Error = "child " + childStatus(*r)
			} else {
				r.Error = "step failed"
			}
		}
		if len(b) == 0 {
			return nil, payloads{}, fmt.Errorf("invocation %d: empty result checkpoint", r.Invocation)
		}
		r.Checkpoint = &engine.Checkpoint{Hash: hash(b), Size: len(b)}
		parts = append(parts, b)
		if !e.Private && len(b) <= engine.PreviewLimit {
			if preview.Results == nil {
				preview.Results = make([][]byte, len(e.Results))
			}
			preview.Results[i] = b
		}
	}
	if e.Kind == engine.ChildCompleted {
		values.children = e.Results
	}
	if e.Failure != "" && e.Kind != engine.Canceled {
		b := []byte(e.Failure)
		e.FailureHash, e.Failure = hash(b), "pipeline failed"
		parts = append(parts, b)
		if !e.Private && len(b) <= engine.PreviewLimit {
			preview.Failure = b
		}
	}
	if len(parts) == 1 {
		values.checkpoint = parts[0]
	} else if len(parts) > 1 {
		values.checkpoint = bytes.Join(parts, nil)
	}
	if preview.Inputs != nil || preview.Results != nil || preview.Failure != nil {
		b, err := json.Marshal(preview)
		if err != nil {
			return nil, payloads{}, err
		}
		values.preview = b
	}
	body, err := json.Marshal(e)
	return body, values, err
}

// Recovery reads private checkpoints; dashboard inspection never does.
// Read the journal and checkpoints from one snapshot. Concurrent retirement
// must not look like checkpoint corruption to a replay or late receipt.
func (s *Store) Load(ctx context.Context, id string) ([]engine.Event, error) {
	tx, err := s.readDB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	return loadEvents(ctx, tx, id)
}

func loadEvents(ctx context.Context, tx *sql.Tx, id string) ([]engine.Event, error) {
	events, err := readEvents(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT seq,value FROM checkpoints WHERE run=? AND seq<=? ORDER BY seq`, id, len(events))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for i := range events {
		e := &events[i]
		if e.StartHash == "" && (e.Signal == nil || e.Signal.ReceivedAt == 0) && e.FailureHash == "" && len(e.Results) == 0 {
			continue
		}
		if !rows.Next() {
			if err := rows.Err(); err != nil {
				return nil, err
			}
			return nil, fmt.Errorf("run %q event %d: missing checkpoint", id, i+1)
		}
		var seq int
		var b []byte
		if err := rows.Scan(&seq, &b); err != nil {
			return nil, err
		}
		if seq != i+1 || !RestoreCheckpoint(e, b) {
			return nil, fmt.Errorf("run %q event %d: invalid checkpoint", id, i+1)
		}
	}
	if rows.Next() {
		return nil, fmt.Errorf("run %q: unexpected checkpoint", id)
	}
	return events, rows.Err()
}

// RestoreCheckpoint validates the delivery's exact boundaries and hashes.
// The recovered payloads borrow b; discard the event if validation fails.
func RestoreCheckpoint(e *engine.Event, b []byte) bool {
	if e.StartHash != "" {
		if e.Kind != engine.Started || len(b) == 0 || hash(b) != e.StartHash {
			return false
		}
		e.ResumeData = b
		return true
	}
	if e.Signal != nil {
		if len(b) == 0 || hash(b) != e.Signal.Digest {
			return false
		}
		e.Signal.Data = b
		return true
	}
	for i := range e.Results {
		r := &e.Results[i]
		c := r.Checkpoint
		if c == nil || c.Size <= 0 || c.Size > len(b) || hash(b[:c.Size]) != c.Hash {
			return false
		}
		if r.Error != "" {
			r.Error = string(b[:c.Size])
		} else {
			r.Output = b[:c.Size:c.Size]
		}
		b = b[c.Size:]
	}
	if e.FailureHash == "" {
		return len(b) == 0
	}
	if len(b) == 0 || hash(b) != e.FailureHash {
		return false
	}
	e.Failure = string(b)
	return true
}

func (s *Store) InspectEvents(ctx context.Context, id string, includePreviews bool) ([]engine.Event, error) {
	if !includePreviews {
		return readEvents(ctx, s.readers, id)
	}
	return s.InspectWindowEvents(ctx, id, 0, 0)
}

// A preview row belongs to one dispatch or delivery, not necessarily a
// contiguous group of invocations. Skip unrelated batches without decoding
// their payloads. Keep the terminal error available on every page.
func (s *Store) InspectWindowEvents(ctx context.Context, id string, offset, limit int) ([]engine.Event, error) {
	events, err := readEvents(ctx, s.readers, id)
	if err != nil {
		return events, err
	}
	visible := func(id engine.ID) bool { return limit == 0 || int(id) > offset && int(id)-offset <= limit }
	needed := func(e *engine.Event) bool {
		if e.FailureHash != "" {
			return true
		}
		for _, a := range e.StepCommands() {
			if visible(a.Invocation) {
				return true
			}
		}
		for i := range e.Results {
			if visible(e.Results[i].Invocation) {
				return true
			}
		}
		return false
	}
	// Narrow the indexed scan before the driver copies any preview blobs.
	// Deliveries can be out of order, so still check batches inside the range.
	first, last := 0, len(events)
	if limit != 0 {
		for first < last && !needed(&events[first]) {
			first++
		}
		for first < last && !needed(&events[last-1]) {
			last--
		}
	}
	if first == last {
		return events, nil
	}
	rows, err := s.readers.QueryContext(ctx, `SELECT seq,value FROM previews WHERE run=? AND seq BETWEEN ? AND ?`, id, first+1, last)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var seq int
		var b sql.RawBytes
		if err := rows.Scan(&seq, &b); err != nil {
			return nil, err
		}
		e := &events[seq-1]
		if limit != 0 && !needed(e) {
			continue
		}
		// A batch has one slot per command/result, even for omitted values.
		p := previews{
			Inputs:  make([][]byte, 0, len(e.Attempts)+len(e.Reused)),
			Results: make([][]byte, 0, len(e.Results)),
		}
		if json.Unmarshal(b, &p) != nil {
			continue
		}
		for i, a := range e.StepCommands() {
			if i >= len(p.Inputs) {
				break
			}
			input := p.Inputs[i]
			if visible(a.Invocation) && len(input) <= engine.PreviewLimit && json.Valid(input) && matchesHash(input, a.InputHash) {
				a.Input = input
			}
		}
		for i, result := range p.Results {
			if i >= len(e.Results) || len(result) == 0 || len(result) > engine.PreviewLimit {
				continue
			}
			r := &e.Results[i]
			if !visible(r.Invocation) || r.Checkpoint == nil || !matchesHash(result, r.Checkpoint.Hash) {
				continue
			}
			if r.Error != "" {
				r.Error = string(result)
			} else if json.Valid(result) {
				r.Output = result
			}
		}
		if len(p.Failure) > 0 && len(p.Failure) <= engine.PreviewLimit && matchesHash(p.Failure, e.FailureHash) {
			e.Failure = string(p.Failure)
		}
	}
	return events, rows.Err()
}
