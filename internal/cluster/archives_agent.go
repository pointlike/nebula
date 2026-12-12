package cluster

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"nebula/internal/artifact"
)

type archiveTransfer struct {
	a       *Agent
	attempt string
	ref     artifact.Ref
}

// After a coordinator transition the same attempt may be adopted a few
// seconds after its first HTTP request. Re-negotiate, never rerun the job.
var errRetryArchive = errors.New("artifact transfer interrupted")

func (a *Agent) transfer(ctx context.Context, attempt string, ref artifact.Ref, upload bool) error {
	if !upload && a.Store.Verify(ctx, ref) == nil {
		return nil
	}
	t := archiveTransfer{a, attempt, ref}
	for retry := 0; ; retry++ {
		err := t.once(ctx, upload)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		retryable := errors.Is(err, errRetryArchive) || retry < 2 && artifact.Interrupted(err)
		if !retryable || retry == 10 {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(min(100*time.Millisecond<<retry, 2*time.Second)):
		}
	}
}

// Only the authenticated coordinator receives these headers or client
// certificate. Object storage uses a separate redirect-refusing client.
func (t archiveTransfer) control(ctx context.Context, method, mode string, body io.Reader) (*http.Response, error) {
	a := t.a
	req, err := http.NewRequestWithContext(ctx, method, a.Server+"/api/artifacts/"+url.PathEscape(t.ref.Digest), body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+a.Key)
	req.Header.Set(agentHeader, a.Info.ID)
	req.Header.Set(attemptHeader, t.attempt)
	req.Header.Set(transferHeader, mode)
	if method == http.MethodPut {
		req.Header.Set(sizeHeader, strconv.FormatInt(t.ref.Size, 10))
	}
	if mode == "relay" {
		req.ContentLength = t.ref.Size
	}
	client := *a.client()
	client.CheckRedirect = agentClient.CheckRedirect
	if mode == "begin" && (client.Timeout == 0 || client.Timeout > 2*heartbeat) {
		client.Timeout = 2 * heartbeat
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, errRetryArchive
	}
	if code := resp.StatusCode; code/100 != 2 {
		resp.Body.Close()
		if code == 403 || code == 409 || code == 429 || code >= 500 {
			return nil, fmt.Errorf("%w: HTTP %d", errRetryArchive, code)
		}
		return nil, fmt.Errorf("artifact %s: HTTP %d", method, code)
	}
	return resp, nil
}

func (t archiveTransfer) put(ctx context.Context, mode string, body io.Reader) error {
	resp, err := t.control(ctx, http.MethodPut, mode, body)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

func (t archiveTransfer) once(ctx context.Context, upload bool) (err error) {
	method, mode := http.MethodGet, "direct"
	if upload {
		method, mode = http.MethodPut, "begin"
	}
	resp, err := t.control(ctx, method, mode, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	kind := resp.Header.Get(transferHeader)
	if kind != "direct" {
		if !upload {
			return t.a.Store.Receive(ctx, t.ref, resp.Body)
		}
		if kind == "complete" {
			return nil
		}
		if kind != "relay" {
			return errors.New("invalid archive grant")
		}
		f, err := t.a.Store.ArchiveContext(ctx, t.ref.Digest)
		if err != nil {
			return err
		}
		defer f.Close()
		return t.put(ctx, "relay", f)
	}

	if upload {
		defer func() {
			if err != nil {
				cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
				defer cancel()
				t.put(cleanup, "abort", nil)
			}
		}()
	}
	var targets []string
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(&targets); err != nil || len(targets) == 0 {
		return errRetryArchive
	}
	if !upload {
		return t.a.Store.Download(ctx, t.ref, targets[0])
	}
	tags, err := t.a.Store.UploadParts(ctx, t.ref, targets)
	if err != nil {
		return err
	}
	data, err := json.Marshal(tags)
	if err != nil {
		return err
	}
	return t.put(ctx, "commit", bytes.NewReader(data))
}
