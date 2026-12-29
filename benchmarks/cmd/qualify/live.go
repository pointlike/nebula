//go:build unix

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"time"

	"nebula/benchmarks/qualification/infra"
)

func (r *run) live() (err error) {
	var b *infra.Backends
	full := r.name != "smoke"
	err = r.step("Disposable PostgreSQL and S3", func(c *check) error {
		ctx, cancel := context.WithTimeout(r.ctx, 60*time.Second)
		defer cancel()
		var e error
		b, e = infra.Start(ctx, r.dir, full)
		return e
	})
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, r.step("Remove disposable services", func(*check) error { return b.Close() }))
	}()
	pg := []string{"NEBULA_TEST_POSTGRES=" + b.Postgres}
	s3 := []string{"NEBULA_TEST_S3_ENDPOINT=" + b.Endpoint, "NEBULA_TEST_S3_BUCKET=" + b.Bucket,
		"AWS_ACCESS_KEY_ID=" + b.AccessKey, "AWS_SECRET_ACCESS_KEY=" + b.SecretKey, "AWS_REGION=us-east-1"}
	if err := r.tests(suite{"Remote artifact integrity", "internal/artifact", "TestS3Endpoint"}, s3); err != nil {
		return err
	}
	if err := r.tests(suite{"Database fencing and disconnect", "internal/postgres", "TestFence TestStalledSocket TestWriterDisconnect"}, pg); err != nil {
		return err
	}
	if full {
		for _, s := range []suite{
			{"Election and stale coordinator", "cmd/nebula", "TestPostgresHAFleet TestManagementTransaction TestAgentRegistrationPersistence"},
			{"Maintenance and receipt fences", "internal/cluster", "TestUpgradeCapacityAndReceiptFences"},
			{"Shared storage recovery", "internal/maintenance", "TestPostgresRemoteVerification TestPostgresRemoteSweep TestPostgresVolumeIdentity"},
			{"Transaction and lease exclusion", "internal/postgres", "TestElection TestReturningKeepsFenceUntilClose"},
		} {
			if err := r.tests(s, pg); err != nil {
				return err
			}
		}
	}
	fleet := suite{"TLS fleet, artifact and failover", "benchmarks/qualification", "TestProductionFleet"}
	env := append(pg, s3...)
	return r.withRestore(b.Restore, func(socket string) error {
		return r.tests(fleet, append(env, "NEBULA_QUALIFY_RESTORE="+socket))
	})
}

// Keep the disposable installation under the parent's control. Only the
// fleet test requests a stopped checkpoint, once, after all peers exit.
func (r *run) withRestore(restore func(context.Context) error, test func(string) error) error {
	path := filepath.Join(r.dir, "restore.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	done := make(chan error, 1)
	var elapsed time.Duration
	go func() {
		conn, e := ln.Accept()
		if e != nil {
			done <- errors.New("fleet never requested a restore")
			return
		}
		defer conn.Close()
		ctx, cancel := context.WithTimeout(r.ctx, 55*time.Second)
		defer cancel()
		start := time.Now()
		if e = restore(ctx); e == nil {
			e = json.NewEncoder(conn).Encode(true)
		}
		elapsed = time.Since(start)
		done <- e
	}()
	err = test(path)
	ln.Close()
	return errors.Join(err, r.step("Confirm shared restore", func(c *check) error {
		err := <-done
		c.Metrics["restore_ms"] = float64(elapsed) / float64(time.Millisecond)
		return err
	}))
}
