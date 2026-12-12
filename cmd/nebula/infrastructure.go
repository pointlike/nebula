package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"time"

	"nebula/internal/artifact"
	"nebula/internal/postgres"
	"nebula/internal/telemetry"
)

// Keep secrets out of the config, run profile, logs and API responses.
func loadS3(path string) (*artifact.S3Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var location struct {
		Endpoint, Region, Bucket, Prefix string
	}
	d := json.NewDecoder(f)
	d.DisallowUnknownFields()
	if err := d.Decode(&location); err != nil {
		return nil, err
	}
	if d.Decode(new(any)) != io.EOF {
		return nil, errors.New("expected a single S3 configuration")
	}
	c := &artifact.S3Config{
		Endpoint: location.Endpoint, Region: location.Region, Bucket: location.Bucket, Prefix: location.Prefix,
		AccessKey: os.Getenv("NEBULA_S3_ACCESS_KEY"), SecretKey: os.Getenv("NEBULA_S3_SECRET_KEY"), SessionToken: os.Getenv("NEBULA_S3_SESSION_TOKEN"),
	}
	if c.AccessKey == "" || c.SecretKey == "" {
		return nil, errors.New("set NEBULA_S3_ACCESS_KEY and NEBULA_S3_SECRET_KEY for --s3-config")
	}
	return c, nil
}

type infrastructure struct {
	postgres.Status
	telemetry.Infrastructure
	Database string `json:"database"`
	Storage  string `json:"storage"`
}

// Sample authority, traffic and recovery state without issuing SQL from
// the metrics endpoint. Only an explicit administrator view reads history.
func (c *coordinator) counters() telemetry.Infrastructure {
	v := telemetry.Infrastructure{Recovering: c.hub.Recovering()}
	if c.term != nil {
		v.Term = c.term.lease.Epoch
		v.DatabaseMicros = c.term.latency.Load()
	}
	if c.objects != nil && c.obs.remote {
		v.Transfers.Uploaded, v.Transfers.Downloaded, v.Transfers.Failures = c.objects.TransferStats()
	} else {
		v.Transfers.Uploaded = c.obs.uploaded.Load()
		v.Transfers.Downloaded = c.obs.downloaded.Load()
		v.Transfers.Failures = c.obs.transferErrors.Load()
	}
	return v
}

func (c *coordinator) infrastructure(ctx context.Context) infrastructure {
	v := infrastructure{Database: "sqlite", Storage: "none", Infrastructure: c.counters()}
	if c.objects != nil {
		v.Storage = "local"
		if c.obs.remote {
			v.Storage = "s3"
		}
	}
	if c.term != nil {
		v.Database = "postgres"
		ctx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		if s, err := c.term.owner.db.Status(ctx); err == nil {
			v.Status = s
		}
	} else {
		v.Leader = "local"
	}
	return v
}
