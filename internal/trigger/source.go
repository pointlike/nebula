package trigger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"nebula/internal/orchestration"
	"nebula/internal/postgres"
	"nebula/internal/project"
)

// Source is a project-owned address. Operator pause state and accounting are
// independent of the published decoder and of individual subscriptions.
type Source struct {
	orchestration.SourceSpec
	Project        string   `json:"project"`
	ID             string   `json:"id"`
	Version        int64    `json:"version"`
	Paused         bool     `json:"paused"`
	Pending        int      `json:"pending"`
	PendingBytes   int64    `json:"pendingBytes"`
	LastReceivedAt int64    `json:"lastReceivedAt,omitempty"`
	Subscriptions  []string `json:"subscriptions"`
	config         string
}

func (s Source) accepts(event string) bool {
	return project.ValidID(event) && (len(s.Events) == 0 || slices.Contains(s.Events, event))
}

var headerName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,126}$`)

func (s Source) validate() error {
	if !project.ValidID(s.Name) || !envName.MatchString(s.SecretEnv) {
		return errors.New("invalid source name or secret environment variable")
	}
	if s.Authentication != "hmac" && (s.Encoding != "" || s.Prefix != "" || s.TimestampHeader != "" || s.ToleranceSeconds != 0) {
		return errors.New("signature fields require HMAC")
	}
	for _, event := range s.Events {
		if !project.ValidID(event) {
			return fmt.Errorf("invalid event type %q", event)
		}
	}
	if s.Kind == "external" {
		if s.Authentication != "bearer" || s.Header != "" || s.EventHeader != "" ||
			s.DeliveryHeader != "" || len(s.Headers) != 0 {
			return errors.New("external events require bearer authentication and a JSON envelope")
		}
		return nil
	}
	if s.Kind != "webhook" || !s.Dynamic || len(s.Headers) > 32 {
		return errors.New("expected a webhook decoder with at most 32 selected headers")
	}
	auth := s.Header
	switch s.Authentication {
	case "bearer":
		if auth != "" && !strings.EqualFold(auth, "Authorization") {
			return errors.New("bearer credentials use Authorization")
		}
		auth = "Authorization"
	case "token", "hmac":
		if !headerName.MatchString(auth) {
			return errors.New("invalid authentication header")
		}
	default:
		return errors.New("invalid webhook authentication")
	}
	if s.Authentication == "hmac" && (len(s.Prefix) > 128 || strings.ContainsAny(s.Prefix, "\r\n") ||
		s.Encoding != "hex" && s.Encoding != "base64") {
		return errors.New("invalid HMAC signature prefix or encoding")
	}
	// The verification credential must never reach project code or a
	// delivery ID. HTTP field names are case-insensitive.
	seen := map[string]bool{strings.ToLower(auth): true, "authorization": true, "cookie": true,
		"set-cookie": true, "proxy-authorization": true, "x-api-key": true}
	check := func(name string) bool {
		key := strings.ToLower(name)
		if !headerName.MatchString(name) || seen[key] {
			return false
		}
		seen[key] = true
		return true
	}
	if s.TimestampHeader != "" {
		if !check(s.TimestampHeader) || s.ToleranceSeconds < 1 || s.ToleranceSeconds > 86400 {
			return errors.New("invalid signed timestamp header or tolerance")
		}
	} else if s.ToleranceSeconds != 0 {
		return errors.New("missing signed timestamp header")
	}
	if !check(s.DeliveryHeader) || s.EventHeader != "" && !check(s.EventHeader) {
		return errors.New("invalid or overlapping delivery and event headers")
	}
	for _, h := range s.Headers {
		if !check(h) {
			return fmt.Errorf("invalid, reserved or duplicate header %q", h)
		}
	}
	return nil
}

// Replace the subscription index in the same transaction as the pipeline
// pointers. Previously accepted work uses source_routes, not this index.
func reconcileSources(ctx context.Context, tx *sql.Tx, name string, specs []orchestration.SourceSpec, program string) (map[string]Source, error) {
	if _, err := tx.ExecContext(ctx, `DELETE FROM source_subscriptions
		WHERE source_id IN (SELECT id FROM event_sources WHERE project=?)`, name); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT name,id FROM event_sources WHERE project=?`, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	old := map[string]string{}
	for rows.Next() {
		var key, addr string
		if err := rows.Scan(&key, &addr); err != nil {
			return nil, err
		}
		old[key] = addr
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make(map[string]Source, len(specs))
	for _, spec := range specs {
		s := Source{SourceSpec: spec, Project: name, ID: old[spec.Name]}
		if err := s.validate(); err != nil {
			return nil, fmt.Errorf("source %q: %w", s.Name, err)
		}
		code := ""
		if s.Dynamic {
			code = program
		}
		// Old receipts may outlive both the source and all of its routes.
		// Pin the project with the name, without treating an upgrade from
		// an identical, project-less spec as an edit to the source.
		legacy, err := json.Marshal(spec)
		if err != nil {
			return nil, err
		}
		config, err := putConfig(ctx, tx, struct {
			orchestration.SourceSpec
			Project string `json:"project"`
		}{spec, name}, code)
		if err != nil {
			return nil, err
		}
		if s.ID == "" {
			s.ID = id("src_")
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO event_sources(id,project,name,config,version)
			VALUES(?,?,?,?,1) ON CONFLICT(id) DO UPDATE SET config=excluded.config,
			version=event_sources.version+CASE WHEN event_sources.config=? THEN 0 ELSE 1 END
			WHERE event_sources.config<>excluded.config`, s.ID, name, s.Name, config, hash(append(legacy, code...)))
		if err != nil {
			return nil, err
		}
		out[s.Name] = s
		delete(old, s.Name)
	}
	for _, addr := range old {
		if _, err := tx.ExecContext(ctx, `DELETE FROM event_sources WHERE id=?`, addr); err != nil {
			return nil, err
		}
	}
	return out, nil
}

const sourceColumns = `s.id,s.project,s.version,s.paused,s.pending,s.pending_bytes,s.last_received,s.config,c.spec`
const sourceJoin = ` FROM event_sources s JOIN trigger_configs c ON c.hash=s.config `

func scanSource(row interface{ Scan(...any) error }) (Source, error) {
	var s Source
	var spec []byte
	var ids string
	err := row.Scan(&s.ID, &s.Project, &s.Version, &s.Paused, &s.Pending, &s.PendingBytes,
		&s.LastReceivedAt, &s.config, &spec, &ids)
	if err == nil {
		err = json.Unmarshal(spec, &s.SourceSpec)
	}
	if err == nil && ids != "" {
		err = json.Unmarshal([]byte(ids), &s.Subscriptions)
	}
	return s, err
}

func (s *Store) GetSource(ctx context.Context, id string) (Source, error) {
	// Public ingress never needs to enumerate the subscriptions here.
	return scanSource(s.db.QueryRowContext(ctx, "SELECT "+sourceColumns+",''"+sourceJoin+"WHERE s.id=?", id))
}

func (s *Store) Sources(ctx context.Context) ([]Source, error) {
	subscriptions := `json_group_array(trigger_id)`
	if postgres.IsDB(s.db) {
		subscriptions = `coalesce(json_agg(trigger_id ORDER BY event,trigger_id),'[]')`
	}
	rows, err := s.readers.QueryContext(ctx, "SELECT "+sourceColumns+`,
		(SELECT `+subscriptions+` FROM source_subscriptions WHERE source_id=s.id)`+sourceJoin+"ORDER BY s.project,s.name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Source{}
	for rows.Next() {
		item, err := scanSource(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Store) PauseSource(ctx context.Context, id string, version int64, pause bool) error {
	res, err := s.db.ExecContext(ctx, `UPDATE event_sources SET paused=?,version=version+CASE WHEN paused<>? THEN 1 ELSE 0 END
		WHERE id=? AND version=?`, pause, pause, id, version)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrConflict
	}
	return nil
}

func (s *Store) Subscriptions(ctx context.Context, id string) ([]Trigger, error) {
	return s.list(ctx, `JOIN source_subscriptions b ON b.trigger_id=t.id WHERE b.source_id=? ORDER BY t.name`, id)
}
