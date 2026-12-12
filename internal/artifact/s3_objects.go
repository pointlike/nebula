package artifact

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	partSize  int64 = 16 << 20
	maxObject int64 = 5 << 40
	maxParts        = 10000
)

// Enlarge parts as needed without allocating a part-sized buffer.
func partLength(size int64) int64 {
	return max(partSize, (size+maxParts-1)/maxParts)
}

func parts(size int64) int {
	return int((size + partLength(size) - 1) / partLength(size))
}

// Bound both concurrency and memory independently of object size. Join all
// in-flight parts before aborting; S3 may otherwise keep late writes.
func transferParts(ctx context.Context, size int64, transfer func(context.Context, int, int64, int64) (string, error)) ([]string, error) {
	tags := make([]string, parts(size))
	if len(tags) == 1 {
		tag, err := transfer(ctx, 0, 0, size)
		return []string{tag}, err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	workers := min(3, len(tags))
	var wg sync.WaitGroup
	for first := range workers {
		wg.Go(func() {
			for i := first; i < len(tags) && ctx.Err() == nil; i += workers {
				off := int64(i) * partLength(size)
				tag, err := transfer(ctx, i, off, min(partLength(size), size-off))
				if err != nil {
					cancel(err)
					return
				}
				tags[i] = tag
			}
		})
	}
	wg.Wait()
	return tags, context.Cause(ctx)
}

func (s *s3Store) remember(digest, tag string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.verified) >= 1024 {
		clear(s.verified)
	}
	s.verified[digest] = tag
}

func (s *s3Store) validator(digest string) http.Header {
	s.mu.Lock()
	defer s.mu.Unlock()
	if tag := s.verified[digest]; validETag(tag) {
		return http.Header{"If-None-Match": {tag}}
	}
	return nil
}

// A warm cache only avoids downloading an unchanged remote object. It never
// masks an outage, deletion, or change to the authoritative version.
func (s *Store) fetch(ctx context.Context, digest string) error {
	if !canonicalDigest.MatchString(digest) {
		return errors.New("invalid artifact digest")
	}
	r := s.s3
	headers := r.validator(digest)
	if headers != nil && s.readLocal(ctx, digest, -1, nil) != nil {
		headers = nil
	}
	resp, err := r.request(ctx, "GET", r.key(digest), nil, headers, nil, 0)
	if err != nil {
		return s.count(&s.transfers.downloaded, 0, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified {
		return nil
	}
	ref := Ref{"tree", digest, resp.ContentLength}
	if ref.Size < 0 || ref.Size > maxObject {
		return s.count(&s.transfers.downloaded, 0, errors.New("invalid S3 object size"))
	}
	err = s.receive(ctx, ref, resp.Body, false)
	if err == nil {
		r.remember(digest, resp.Header.Get("ETag"))
	}
	return s.count(&s.transfers.downloaded, ref.Size, err)
}

// Verify always streams the authoritative bytes. ETags (including multipart
// ETags) are validators for HTTP caches, never content hashes.
func (s *Store) verifyRemote(ctx context.Context, ref Ref) error {
	if !canonicalDigest.MatchString(ref.Digest) || ref.Size > maxObject {
		return errors.New("invalid S3 artifact reference")
	}
	tag, err := s.s3.check(ctx, s.s3.key(ref.Digest), ref, nil)
	if err == nil {
		s.s3.remember(ref.Digest, tag)
	}
	return s.count(&s.transfers.downloaded, ref.Size, err)
}

func (s *s3Store) check(ctx context.Context, key string, ref Ref, headers http.Header) (string, error) {
	resp, err := s.request(ctx, "GET", key, nil, headers, nil, 0)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified {
		return "", s3Status(resp.StatusCode)
	}
	if resp.ContentLength != ref.Size {
		return "", fmt.Errorf("%w: S3 size mismatch", errCorrupt)
	}
	return resp.Header.Get("ETag"), copyVerified(ctx, io.Discard, resp.Body, ref)
}

func (s *Store) publishRemote(ctx context.Context, f *os.File, ref Ref) error {
	if ref.Size > maxObject {
		return errors.New("S3 artifact exceeds 5 TiB")
	}
	r := s.s3
	key := r.key(ref.Digest)
	// Avoid resending a large archive on every unchanged checkout, and
	// refuse to replace even a corrupt value already occupying a CAS key.
	if tag, err := r.check(ctx, key, ref, r.validator(ref.Digest)); !errors.Is(err, os.ErrNotExist) {
		if errors.Is(err, s3Status(http.StatusNotModified)) {
			return nil
		}
		if err == nil {
			r.remember(ref.Digest, tag)
		}
		return s.count(&s.transfers.downloaded, ref.Size, err)
	}
	var err error
	if ref.Size <= partSize {
		h := newOnly()
		h.Set("X-Amz-Content-Sha256", strings.TrimPrefix(ref.Digest, "sha256:"))
		var tag string
		tag, err = r.put(ctx, key, nil, h, io.NewSectionReader(f, 0, ref.Size), ref.Size)
		if err == nil {
			r.remember(ref.Digest, tag)
		}
	} else {
		err = r.multipart(ctx, key, ref.Size, func(ctx context.Context, q url.Values, off, n int64) (string, error) {
			sum := sha256.New()
			if _, err := io.Copy(sum, reader{ctx, io.NewSectionReader(f, off, n)}); err != nil {
				return "", err
			}
			h := make(http.Header)
			h.Set("X-Amz-Content-Sha256", hex.EncodeToString(sum.Sum(nil)))
			return r.put(ctx, key, q, h, io.NewSectionReader(f, off, n), n)
		})
	}
	return s.published(ctx, ref, err)
}

func (s *Store) published(ctx context.Context, ref Ref, err error) error {
	// A racing publisher is successful only if it published our exact bytes.
	if errors.Is(err, s3Status(412)) || errors.Is(err, s3Status(409)) {
		return s.verifyRemote(ctx, ref)
	}
	return s.count(&s.transfers.uploaded, ref.Size, err)
}

func newOnly() http.Header { return http.Header{"If-None-Match": {"*"}} }

func (s *s3Store) put(ctx context.Context, key string, q url.Values, h http.Header, src io.Reader, n int64) (string, error) {
	resp, err := s.request(ctx, "PUT", key, q, h, src, n)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	tag := resp.Header.Get("ETag")
	if tag == "" {
		return "", errors.New("missing S3 ETag")
	}
	return tag, nil
}

type multipart struct {
	s       *s3Store
	key, id string
}

func (s *s3Store) start(ctx context.Context, key string) (*multipart, error) {
	resp, err := s.request(ctx, "POST", key, url.Values{"uploads": {""}}, nil, nil, 0)
	if err != nil {
		return nil, err
	}
	var result struct {
		XMLName xml.Name `xml:"InitiateMultipartUploadResult"`
		ID      string   `xml:"UploadId"`
	}
	if err := decodeXML(resp, &result); err != nil || result.ID == "" {
		return nil, errors.New("failed to start S3 multipart upload")
	}
	return &multipart{s, key, result.ID}, nil
}

func (m *multipart) query(number int) url.Values {
	q := url.Values{"uploadId": {m.id}}
	if number > 0 {
		q.Set("partNumber", strconv.Itoa(number))
	}
	return q
}

func (m *multipart) complete(ctx context.Context, tags []string) error {
	type part struct {
		PartNumber int
		ETag       string
	}
	var body struct {
		XMLName xml.Name `xml:"CompleteMultipartUpload"`
		Parts   []part   `xml:"Part"`
	}
	for i, tag := range tags {
		if tag == "" || len(tag) > 256 {
			return errors.New("invalid S3 ETag")
		}
		body.Parts = append(body.Parts, part{i + 1, tag})
	}
	b, err := xml.Marshal(body)
	if err != nil {
		return err
	}
	h := newOnly()
	h.Set("X-Amz-Content-Sha256", hashHex(b))
	resp, err := m.s.request(ctx, "POST", m.key, m.query(0), h, bytes.NewReader(b), int64(len(b)))
	if err != nil {
		return err
	}
	var result struct {
		XMLName xml.Name `xml:"CompleteMultipartUploadResult"`
		ETag    string
	}
	if err := decodeXML(resp, &result); err != nil || result.ETag == "" {
		return errors.New("S3 multipart completion failed")
	}
	return nil
}

// Abort and stage deletion must still run after cancellation or timeout.
// Lifecycle rules cover crashes and ambiguous failures during initiation.
func (s *s3Store) cleanup(key string, q url.Values) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if resp, err := s.request(ctx, "DELETE", key, q, nil, nil, 0); err == nil {
		resp.Body.Close()
	}
}

func (s *s3Store) multipart(ctx context.Context, key string, size int64, part func(context.Context, url.Values, int64, int64) (string, error)) error {
	m, err := s.start(ctx, key)
	if err != nil {
		return err
	}
	tags, err := transferParts(ctx, size, func(ctx context.Context, i int, off, n int64) (string, error) {
		return part(ctx, m.query(i+1), off, n)
	})
	if err == nil {
		err = m.complete(ctx, tags)
	}
	if err != nil {
		s.cleanup(key, m.query(0))
	}
	return err
}

// Upload is a coordinator-owned, single-use staging upload. Only part PUTs
// are delegated, even for one-part archives. After completion no agent can
// change the verified source between the GET and server-side part copies.
type Upload struct {
	store *Store
	ref   Ref
	stage *multipart
	timer *time.Timer
	once  sync.Once
}

func (s *Store) BeginUpload(ctx context.Context, ref Ref) (*Upload, []string, error) {
	if s.s3 == nil || !canonicalDigest.MatchString(ref.Digest) || ref.Kind != "tree" || ref.Size <= 0 || ref.Size > maxObject {
		return nil, nil, errors.New("invalid S3 upload")
	}
	var nonce [24]byte
	rand.Read(nonce[:])
	stage, err := s.s3.start(ctx, s.s3.cfg.Prefix+"staging/"+hex.EncodeToString(nonce[:]))
	if err != nil {
		s.transfers.failures.Add(1)
		return nil, nil, err
	}
	u := &Upload{store: s, ref: ref, stage: stage}
	urls := make([]string, parts(ref.Size))
	for i := range urls {
		if err := ctx.Err(); err != nil {
			u.expire()
			return nil, nil, err
		}
		off := int64(i) * partLength(ref.Size)
		n := min(partLength(ref.Size), ref.Size-off)
		urls[i] = s.s3.presign("PUT", stage.key, stage.query(i+1), n)
	}
	u.timer = time.AfterFunc(grantLifetime, u.expire)
	return u, urls, nil
}

func (u *Upload) Abort() {
	u.timer.Stop()
	u.expire()
}

func (u *Upload) expire() {
	u.once.Do(func() {
		u.store.transfers.failures.Add(1)
		u.stage.s.cleanup(u.stage.key, u.stage.query(0))
	})
}

func (u *Upload) Commit(ctx context.Context, tags []string) error {
	err := errors.New("S3 upload expired")
	u.once.Do(func() {
		u.timer.Stop()
		err = u.commit(ctx, tags)
	})
	return err
}

func (u *Upload) commit(ctx context.Context, tags []string) error {
	m, r, ref := u.stage, u.stage.s, u.ref
	if len(tags) != parts(ref.Size) {
		r.cleanup(m.key, m.query(0))
		u.store.transfers.failures.Add(1)
		return errors.New("invalid S3 part count")
	}
	defer r.cleanup(m.key, nil)
	if err := m.complete(ctx, tags); err != nil {
		r.cleanup(m.key, m.query(0))
		u.store.transfers.failures.Add(1)
		return err
	}
	tag, err := r.check(ctx, m.key, ref, nil)
	if err == nil && !validETag(tag) {
		err = errors.New("S3 staging object lacks a valid ETag")
	}
	if err != nil {
		u.store.transfers.failures.Add(1)
		return err
	}
	key := r.key(ref.Digest)
	err = r.multipart(ctx, key, ref.Size, func(ctx context.Context, q url.Values, off, n int64) (string, error) {
		h := make(http.Header)
		h.Set("X-Amz-Copy-Source", "/"+r.cfg.Bucket+"/"+m.key)
		h.Set("X-Amz-Copy-Source-If-Match", tag)
		if n != ref.Size {
			h.Set("X-Amz-Copy-Source-Range", fmt.Sprintf("bytes=%d-%d", off, off+n-1))
		}
		resp, err := r.request(ctx, "PUT", key, q, h, nil, 0)
		if err != nil {
			return "", err
		}
		var result struct {
			XMLName xml.Name `xml:"CopyPartResult"`
			ETag    string
		}
		if err := decodeXML(resp, &result); err != nil {
			return "", err
		}
		return result.ETag, nil
	})
	return u.store.published(ctx, ref, err)
}
