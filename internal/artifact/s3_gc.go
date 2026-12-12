package artifact

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// BindRemote reserves a dedicated CAS prefix for one journal. Only startup
// may initialize an empty prefix; maintenance must find the marker intact.
func (s *Store) BindRemote(ctx context.Context, id string, create bool) error {
	if s.s3 == nil || len(id) != 32 {
		return errors.New("invalid S3 storage identity")
	}
	key := s.s3.cfg.Prefix + ".nebula-owner"
	resp, err := s.s3.request(ctx, "GET", key, nil, nil, nil, 0)
	if create && errors.Is(err, os.ErrNotExist) {
		// Check the entire namespace. WalkRemote deliberately ignores
		// non-CAS keys, which are also evidence of another owner's data.
		q := url.Values{"list-type": {"2"}, "prefix": {s.s3.cfg.Prefix}, "max-keys": {"1"}}
		list, err := s.s3.request(ctx, "GET", "", q, nil, nil, 0)
		if err != nil {
			return err
		}
		var page struct {
			XMLName     xml.Name `xml:"ListBucketResult"`
			IsTruncated bool
			Contents    []struct{}
		}
		if err := decodeXML(list, &page); err != nil {
			return err
		}
		if page.IsTruncated || len(page.Contents) != 0 {
			return errors.New("cannot claim a nonempty S3 archive prefix")
		}
		h := newOnly()
		h.Set("X-Amz-Content-Sha256", hashHex([]byte(id)))
		_, err = s.s3.put(ctx, key, nil, h, strings.NewReader(id), int64(len(id)))
		if err != nil && !errors.Is(err, s3Status(412)) {
			return err
		}
		return s.BindRemote(ctx, id, false)
	}
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, int64(len(id)+1)))
	if err != nil || string(data) != id {
		return errors.New("S3 archive owner does not match the journal")
	}
	return nil
}

// RemoteObject is a GC candidate, not an arbitrary bucket key.
type RemoteObject struct {
	Digest   string
	Size     int64
	Modified time.Time
	ETag     string
}

// WalkRemote visits only canonical final artifacts. Never collect staging
// keys, foreign keys, or objects outside the configured prefix. Complete
// marking before deleting, under the same writer exclusion as local GC.
func (s *Store) WalkRemote(ctx context.Context, visit func(RemoteObject) error) error {
	if s.s3 == nil {
		return errors.New("S3 store required")
	}
	prefix := s.s3.cfg.Prefix + "sha256/"
	q := url.Values{"list-type": {"2"}, "prefix": {prefix}}
	for {
		resp, err := s.s3.request(ctx, "GET", "", q, nil, nil, 0)
		if err != nil {
			return err
		}
		var page struct {
			XMLName               xml.Name `xml:"ListBucketResult"`
			IsTruncated           bool
			NextContinuationToken string
			Contents              []struct {
				Key, ETag    string
				LastModified time.Time
				Size         int64
			}
		}
		if err := decodeXML(resp, &page); err != nil {
			return err
		}
		for _, obj := range page.Contents {
			if err := ctx.Err(); err != nil {
				return err
			}
			sum := strings.TrimSuffix(strings.TrimPrefix(obj.Key, prefix), ".tar")
			digest := "sha256:" + sum
			if !canonicalDigest.MatchString(digest) || obj.Key != s.s3.key(digest) {
				continue
			}
			if obj.LastModified.IsZero() || obj.Size < 0 || !validETag(obj.ETag) {
				return errors.New("invalid S3 listing")
			}
			if err := visit(RemoteObject{digest, obj.Size, obj.LastModified, obj.ETag}); err != nil {
				return err
			}
		}
		if !page.IsTruncated {
			return nil
		}
		if page.NextContinuationToken == "" || page.NextContinuationToken == q.Get("continuation-token") {
			return errors.New("invalid S3 continuation")
		}
		q.Set("continuation-token", page.NextContinuationToken)
	}
}

func validETag(tag string) bool {
	return len(tag) > 2 && tag[0] == '"' && tag[len(tag)-1] == '"' && !strings.ContainsAny(tag[1:len(tag)-1], "\"\r\n")
}

// DeleteRemote requires an endpoint enforcing conditional DeleteObject and
// a caller holding writer exclusion that has rechecked reachability. If-Match
// alone cannot distinguish a newly referenced object with identical bytes.
func (s *Store) DeleteRemote(ctx context.Context, obj RemoteObject) error {
	if s.s3 == nil || !canonicalDigest.MatchString(obj.Digest) || !validETag(obj.ETag) {
		return errors.New("invalid S3 deletion")
	}
	h := http.Header{"If-Match": {obj.ETag}}
	resp, err := s.s3.request(ctx, "DELETE", s.s3.key(obj.Digest), nil, h, nil, 0)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}
