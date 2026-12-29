// Package infra provisions disposable loopback backends for qualification.
package infra

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	_ "github.com/lib/pq"

	"nebula/internal/artifact"
)

const (
	postgres = "postgres:16-alpine"
	seaweed  = "chrislusf/seaweedfs:4.48"
	pgdata   = "/var/lib/postgresql/data:size=640m,uid=70,gid=70,mode=0700"
)

// Backends contains credentials. Never include it in a report or log.
type Backends struct {
	Postgres, Endpoint, Bucket, AccessKey, SecretKey string

	dir, primary, s3 string
	replicated       bool
	containers       []string
}

// Start uses cached images only. The caller must Close the returned deployment.
func Start(ctx context.Context, dir string, replicated bool) (_ *Backends, err error) {
	// Published ports refer to the Docker host's loopback interface.
	// Refuse a remote context before creating any resources there.
	host, err := docker(ctx, "", "context", "inspect", "--format", "{{.Endpoints.docker.Host}}")
	if err != nil || !strings.HasPrefix(host, "unix://") {
		return nil, errors.New("qualification requires a local Docker Engine on a Unix socket")
	}
	b := &Backends{
		dir: dir, replicated: replicated, Bucket: "nebula-" + strings.ToLower(rand.Text()),
		AccessKey: rand.Text()[:20], SecretKey: rand.Text(),
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, b.Close())
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	password := rand.Text()
	b.primary, err = b.container(ctx, "POSTGRES_PASSWORD="+password+"\nPOSTGRES_DB=nebula\nPOSTGRES_INITDB_ARGS=--auth-host=scram-sha-256",
		"--memory=1g", "--tmpfs", pgdata, "-p", "127.0.0.1::5432", postgres,
		"postgres", "-c", "shared_buffers=32MB", "-c", "max_wal_size=128MB", "-c", "min_wal_size=32MB")
	if err != nil {
		return nil, fmt.Errorf("start cached %s: %w", postgres, err)
	}
	addr, err := docker(ctx, "", "port", b.primary, "5432/tcp")
	if err != nil {
		return nil, err
	}
	b.Postgres = "postgres://postgres:" + password + "@" + addr + "/nebula?sslmode=disable&connect_timeout=3"

	// Keep the port and tmpfs alive across a cold restart of SeaweedFS.
	b.s3, err = b.container(ctx, "AWS_ACCESS_KEY_ID="+b.AccessKey+"\nAWS_SECRET_ACCESS_KEY="+b.SecretKey,
		"--memory=1536m", "--tmpfs", "/data:size=1g,mode=1777", "-p", "127.0.0.1::8333",
		"--user=seaweed", "--init", "--entrypoint=tail", seaweed, "-f", "/dev/null")
	if err != nil {
		return nil, fmt.Errorf("start cached %s: %w", seaweed, err)
	}
	addr, err = docker(ctx, "", "port", b.s3, "8333/tcp")
	if err != nil {
		return nil, err
	}
	b.Endpoint = "http://" + addr
	if err = b.startS3(ctx, "-bucket="+b.Bucket); err != nil {
		return nil, err
	}
	if err = b.checkPostgres(ctx, password); err != nil {
		return nil, err
	}
	return b, nil
}

// Use stdin for credentials. Do not propagate command lines, container logs,
// PostgreSQL diagnostics or stderr: they can contain credentials.
func docker(ctx context.Context, input string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stdin = strings.NewReader(input)
	var out strings.Builder
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", fmt.Errorf("docker %s: %w", args[0], err)
	}
	return strings.TrimSpace(out.String()), nil
}

func (b *Backends) container(ctx context.Context, env string, args ...string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// Finish collecting the ID even if the caller cancels during create.
	create, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	opts := []string{"create", "--pull=never", "--log-driver=none", "--label=nebula.qualification=" + b.Bucket, "--env-file=/dev/stdin"}
	id, err := docker(create, env, append(opts, args...)...)
	if err != nil {
		return "", err
	}
	b.containers = append(b.containers, id)
	_, err = docker(ctx, "", "start", id)
	return id, err
}

// Close removes only containers created by Start, including anonymous volumes.
func (b *Backends) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var errs []error
	for _, id := range slices.Backward(b.containers) {
		if _, err := docker(ctx, "", "rm", "-fv", id); err != nil {
			errs = append(errs, fmt.Errorf("remove %s: %w", id, err))
		}
	}
	b.containers = nil
	return errors.Join(errs...)
}

func wait(ctx context.Context, service string, ready func() bool) error {
	for !ready() {
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for %s: %w", service, ctx.Err())
		case <-time.After(150 * time.Millisecond):
		}
	}
	return nil
}

func (b *Backends) startS3(ctx context.Context, options ...string) error {
	args := []string{"exec", "-d", b.s3, "sh", "-ec", `
		mkdir -p live
		cd live
		exec weed mini -dir=/data/live -master.telemetry=false -admin.ui=false -webdav=false -volume.max=32 "$@"
	`, "sh"}
	if _, err := docker(ctx, "", append(args, options...)...); err != nil {
		return err
	}
	dir, err := os.MkdirTemp(b.dir, "s3-probe-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	store, err := artifact.OpenS3(dir, artifact.S3Config{
		Endpoint: b.Endpoint, Bucket: b.Bucket, AccessKey: b.AccessKey, SecretKey: b.SecretKey,
	})
	if err != nil {
		return err
	}
	return wait(ctx, "signed S3 bucket listing", func() bool {
		return store.WalkRemote(ctx, func(artifact.RemoteObject) error { return nil }) == nil
	})
}

// A nonempty password requests initial provisioning of the standby.
func (b *Backends) checkPostgres(ctx context.Context, password string) error {
	db, err := sql.Open("postgres", b.Postgres)
	if err != nil {
		return errors.New("invalid PostgreSQL configuration")
	}
	defer db.Close()
	if err := wait(ctx, "PostgreSQL", func() bool { return db.PingContext(ctx) == nil }); err != nil || !b.replicated {
		return err
	}
	if password != "" {
		// Share only the primary's network namespace. The standby has its
		// own PGDATA and listens on an unpublished container loopback port.
		_, err := b.container(ctx, "PGPASSWORD="+password, "--network=container:"+b.primary,
			"--memory=1g", "--tmpfs", pgdata, "--user=postgres", postgres, "sh", "-ec", `
				pg_basebackup -h 127.0.0.1 -p 5432 -U postgres -D "$PGDATA" -R -c fast
				exec postgres -h 127.0.0.1 -p 5433 -c shared_buffers=32MB
			`)
		if err != nil {
			return fmt.Errorf("start standby: %w", err)
		}
		for _, q := range []string{"ALTER SYSTEM SET synchronous_standby_names = '*'", "SELECT pg_reload_conf()"} {
			if _, err := db.ExecContext(ctx, q); err != nil {
				return errors.New("configure synchronous replication")
			}
		}
	}
	// Demand both a durable flush and replay of a new WAL record.
	var lsn string
	if err := db.QueryRowContext(ctx, "SELECT pg_create_restore_point('qualification')").Scan(&lsn); err != nil {
		return errors.New("create replication checkpoint")
	}
	return wait(ctx, "synchronous standby flush and replay", func() bool {
		var ok bool
		err := db.QueryRowContext(ctx, `SELECT current_setting('fsync') = 'on'
			AND current_setting('synchronous_commit') = 'on' AND EXISTS (
				SELECT FROM pg_stat_replication WHERE state='streaming' AND sync_state='sync'
				AND flush_lsn >= $1::pg_lsn AND replay_lsn >= $1::pg_lsn)`, lsn).Scan(&ok)
		return err == nil && ok
	})
}

// Restore requires all clients to be stopped. Rebuild a fresh database and
// extract a cold snapshot of all S3 data and metadata, preserving both URLs.
func (b *Backends) Restore(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if _, err := docker(ctx, "", "exec", "--user=postgres", b.primary, "sh", "-ec", `
		set -o pipefail
		createdb -T template0 nebula_restore
		pg_dump -Fc nebula | pg_restore --exit-on-error -d nebula_restore
		dropdb nebula
		psql -v ON_ERROR_STOP=1 -d postgres -c 'ALTER DATABASE nebula_restore RENAME TO nebula'
	`); err != nil {
		return fmt.Errorf("restore PostgreSQL: %w", err)
	}
	if err := b.checkPostgres(ctx, ""); err != nil {
		return err
	}
	if _, err := docker(ctx, "", "exec", b.s3, "sh", "-ec", `
		set -o pipefail
		pid=$(pidof weed)
		kill -TERM "$pid"
		while kill -0 "$pid" 2>/dev/null; do sleep 0.1; done
		mv live checkpoint
		mkdir live
		tar -C checkpoint -cf - . | tar -C live -xf -
		rm -r checkpoint
	`); err != nil {
		return fmt.Errorf("restore SeaweedFS: %w", err)
	}
	return b.startS3(ctx)
}
