package artifact

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"time"
)

// Presigned URLs are short-lived bearer capabilities. Never put them into
// errors, traces or durable state.
func (s *s3Store) presign(method, key string, q url.Values, size int64) string {
	req, _ := http.NewRequest(method, s.cfg.Endpoint+"/"+s.cfg.Bucket+"/"+key, nil)
	req.ContentLength = size
	s.sign(req, q, true, time.Now())
	return req.URL.String()
}

func (s *Store) DownloadURL(digest string) (string, error) {
	if s.s3 == nil || !canonicalDigest.MatchString(digest) {
		return "", errors.New("invalid S3 download")
	}
	return s.s3.presign("GET", s.s3.key(digest), nil, 0), nil
}

func directRequest(ctx context.Context, method, target string, src io.Reader, n int64) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, src)
	if err != nil || !safeOrigin(req.URL) || req.URL.Query().Get("X-Amz-Signature") == "" {
		return nil, errors.New("invalid S3 grant")
	}
	req.ContentLength = n
	return sendStorage(req)
}

// Download verifies before making the input visible to an agent.
func (s *Store) Download(ctx context.Context, ref Ref, target string) error {
	resp, err := directRequest(ctx, "GET", target, nil, 0)
	if err == nil {
		defer resp.Body.Close()
		err = s.Receive(ctx, ref, resp.Body)
	}
	return s.count(&s.transfers.downloaded, ref.Size, err)
}

// UploadParts streams from the agent's immutable archive. Retries reopen a
// section, never the process that produced it.
func (s *Store) UploadParts(ctx context.Context, ref Ref, targets []string) ([]string, error) {
	if ref.Size <= 0 || ref.Size > maxObject || len(targets) != parts(ref.Size) {
		return nil, errors.New("invalid S3 upload grant")
	}
	f, err := s.ArchiveContext(ctx, ref.Digest)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	tags, err := transferParts(ctx, ref.Size, func(ctx context.Context, i int, off, n int64) (string, error) {
		for attempt := 0; ; attempt++ {
			resp, err := directRequest(ctx, "PUT", targets[i], io.NewSectionReader(f, off, n), n)
			if err == nil {
				resp.Body.Close()
				tag := resp.Header.Get("ETag")
				if tag == "" {
					return "", errors.New("missing S3 part ETag")
				}
				return tag, nil
			}
			if attempt == 2 || !Interrupted(err) {
				return "", err
			}
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(100 * time.Millisecond << attempt):
			}
		}
	})
	return tags, s.count(&s.transfers.uploaded, ref.Size, err)
}
