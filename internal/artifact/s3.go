package artifact

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// S3Config addresses an existing bucket on a path-style, Signature V4 endpoint.
// Credentials belong only on the coordinator. Use a private, dedicated prefix.
type S3Config struct {
	Endpoint     string `json:"endpoint"`
	Region       string `json:"region"`
	Bucket       string `json:"bucket"`
	Prefix       string `json:"prefix"`
	AccessKey    string `json:"-"`
	SecretKey    string `json:"-"`
	SessionToken string `json:"-"`
}

type s3Store struct {
	cfg S3Config
	// A bounded hint for conditional GETs, never evidence of integrity.
	mu       sync.Mutex
	verified map[string]string
}

type transferStats struct {
	uploaded, downloaded, failures atomic.Uint64
}

// TransferStats reports completed S3 transfer bytes and failed transfers on
// this store. Local-only copies and cache hits don't contribute.
func (s *Store) TransferStats() (uploaded, downloaded, failures uint64) {
	return s.transfers.uploaded.Load(), s.transfers.downloaded.Load(), s.transfers.failures.Load()
}

func (s *Store) count(counter *atomic.Uint64, n int64, err error) error {
	if err != nil {
		s.transfers.failures.Add(1)
	} else {
		counter.Add(uint64(n))
	}
	return err
}

var (
	bucketName      = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	regionName      = regexp.MustCompile(`^[a-z0-9-]+$`)
	pathSegment     = regexp.MustCompile(`^[a-zA-Z0-9_.~-]+$`)
	canonicalDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// OpenS3 uses dir as a disposable cache. The bucket must provide strongly
// consistent conditional writes (If-None-Match: * on both PUT and multipart
// completion), UploadPartCopy, and Content-Length on object reads.
func OpenS3(dir string, cfg S3Config) (*Store, error) {
	cfg.Endpoint = strings.TrimSuffix(cfg.Endpoint, "/")
	u, err := url.Parse(cfg.Endpoint)
	if err != nil || !safeOrigin(u) || u.Path != "" || u.RawQuery != "" || u.ForceQuery || strings.Contains(cfg.Endpoint, "#") {
		return nil, errors.New("S3 endpoint must be an HTTPS origin (HTTP allowed on loopback)")
	}
	if cfg.Region == "" {
		cfg.Region = "us-east-1"
	}
	if !regionName.MatchString(cfg.Region) || !bucketName.MatchString(cfg.Bucket) || strings.Contains(cfg.Bucket, "..") || net.ParseIP(cfg.Bucket) != nil {
		return nil, errors.New("invalid S3 region or bucket")
	}
	if !pathSegment.MatchString(cfg.AccessKey) || cfg.SecretKey == "" || strings.ContainsAny(cfg.SessionToken, " \r\n\t") {
		return nil, errors.New("invalid S3 credentials")
	}
	if strings.HasPrefix(cfg.Prefix, "/") || len(cfg.Prefix) > 940 {
		return nil, errors.New("invalid S3 prefix")
	}
	cfg.Prefix = strings.TrimSuffix(cfg.Prefix, "/")
	if cfg.Prefix != "" {
		for part := range strings.SplitSeq(cfg.Prefix, "/") {
			if !pathSegment.MatchString(part) || part == "." || part == ".." {
				return nil, errors.New("invalid S3 prefix")
			}
		}
		cfg.Prefix += "/"
	}
	s, err := Open(dir)
	if err != nil {
		return nil, err
	}
	s.s3 = &s3Store{cfg: cfg, verified: make(map[string]string)}
	return s, nil
}

func safeOrigin(u *url.URL) bool {
	return u.Hostname() != "" && u.User == nil && u.Fragment == "" &&
		(u.Scheme == "https" || u.Scheme == "http" && (u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback()))
}

func (s *Store) Remote() bool { return s.s3 != nil }

// Namespace is the normalized, credential-free execution fingerprint. A
// replica's cache directory and any credential rotation are deliberately
// absent. Include delimiters so different components cannot collide.
func (s *Store) Namespace() string {
	c := s.s3.cfg
	return "s3-v1:" + hashHex([]byte(strings.Join([]string{c.Endpoint, c.Region, c.Bucket, c.Prefix}, "\x00")))
}

func (s *s3Store) key(digest string) string {
	return s.cfg.Prefix + "sha256/" + strings.TrimPrefix(digest, "sha256:") + ".tar"
}

const grantLifetime = 15 * time.Minute

// Never use the coordinator client here: even redirects to the same host
// must not carry a signed URL, agent credentials or its client certificate.
var storageClient = &http.Client{
	Timeout:       30 * time.Minute,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

type s3Status int

func (e s3Status) Error() string        { return fmt.Sprintf("S3: HTTP %d", e) }
func (e s3Status) Is(target error) bool { return e == 404 && target == os.ErrNotExist }

var errTransport = errors.New("S3: transport failure")

// Interrupted distinguishes a retryable transfer from a corrupt archive,
// access denial, redirect or permanent local failure.
func Interrupted(err error) bool {
	var status s3Status
	var network net.Error
	return errors.Is(err, errTransport) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.As(err, &network) || errors.As(err, &status) && (status == 429 || status >= 500)
}

func sendStorage(req *http.Request) (*http.Response, error) {
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := storageClient.Do(req)
	if err != nil {
		if req.Context().Err() != nil {
			return nil, req.Context().Err()
		}
		// *url.Error contains the complete signing capability.
		return nil, errTransport
	}
	unchanged := resp.StatusCode == 304 && req.Method == "GET" && req.Header.Get("If-None-Match") != ""
	if resp.StatusCode != 200 && !(req.Method == "DELETE" && resp.StatusCode == 204) && !unchanged {
		resp.Body.Close()
		return nil, s3Status(resp.StatusCode)
	}
	return resp, nil
}

func hashHex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func mac(key []byte, value string) []byte {
	m := hmac.New(sha256.New, key)
	io.WriteString(m, value)
	return m.Sum(nil)
}

// Only bucket names, unreserved prefix segments and internal object names
// reach the path. Query values (notably UploadId and STS tokens) need AWS
// percent encoding, not application/x-www-form-urlencoded spaces.
func (s *s3Store) sign(req *http.Request, q url.Values, presign bool, now time.Time) {
	if q == nil {
		q = make(url.Values)
	}
	c := s.cfg
	stamp := now.UTC().Format("20060102T150405Z")
	date := stamp[:8]
	scope := date + "/" + c.Region + "/s3/aws4_request"
	credential := c.AccessKey + "/" + scope
	const algorithm = "AWS4-HMAC-SHA256"
	payload := req.Header.Get("X-Amz-Content-Sha256")
	if payload == "" {
		payload = "UNSIGNED-PAYLOAD"
	}
	names := []string{"host"}
	if presign {
		q.Set("X-Amz-Algorithm", algorithm)
		q.Set("X-Amz-Credential", credential)
		q.Set("X-Amz-Date", stamp)
		lifetime := grantLifetime
		if req.Method == http.MethodGet {
			// A GET is used immediately and S3 checks expiry at the start
			// of the request. Part URLs have to last the whole upload.
			lifetime = time.Minute
		}
		q.Set("X-Amz-Expires", strconv.Itoa(int(lifetime/time.Second)))
		if c.SessionToken != "" {
			q.Set("X-Amz-Security-Token", c.SessionToken)
		}
		if req.Method == http.MethodPut {
			names = append(names, "content-length")
		}
	} else {
		req.Header.Set("X-Amz-Date", stamp)
		req.Header.Set("X-Amz-Content-Sha256", payload)
		if c.SessionToken != "" {
			req.Header.Set("X-Amz-Security-Token", c.SessionToken)
		}
		for name := range req.Header {
			names = append(names, strings.ToLower(name))
		}
	}
	slices.Sort(names)
	signed := strings.Join(names, ";")
	if presign {
		q.Set("X-Amz-SignedHeaders", signed)
	}
	req.URL.RawQuery = strings.ReplaceAll(q.Encode(), "+", "%20")
	var headers strings.Builder
	for _, name := range names {
		v := req.Header.Get(name)
		switch name {
		case "host":
			v = req.Host
		case "content-length":
			v = strconv.FormatInt(req.ContentLength, 10)
		}
		headers.WriteString(name + ":" + v + "\n")
	}
	canonical := strings.Join([]string{req.Method, req.URL.EscapedPath(), req.URL.RawQuery, headers.String(), signed, payload}, "\n")
	text := strings.Join([]string{algorithm, stamp, scope, hashHex([]byte(canonical))}, "\n")
	key := mac(mac(mac(mac([]byte("AWS4"+c.SecretKey), date), c.Region), "s3"), "aws4_request")
	signature := hex.EncodeToString(mac(key, text))
	if presign {
		req.URL.RawQuery += "&X-Amz-Signature=" + signature
	} else {
		req.Header.Set("Authorization", algorithm+" Credential="+credential+", SignedHeaders="+signed+", Signature="+signature)
	}
}

func (s *s3Store) request(ctx context.Context, method, key string, q url.Values, headers http.Header, body io.Reader, length int64) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, s.cfg.Endpoint+"/"+s.cfg.Bucket+"/"+key, body)
	if err != nil {
		return nil, errors.New("invalid S3 request")
	}
	if headers != nil {
		req.Header = headers
	}
	req.ContentLength = length
	s.sign(req, q, false, time.Now())
	return sendStorage(req)
}

// Multipart completion and part copy may return an embedded Error in HTTP
// 200. Require the exact XML result type, even after leading heartbeats.
func decodeXML(resp *http.Response, out any) error {
	defer resp.Body.Close()
	const limit = 4 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(data) > limit || xml.Unmarshal(data, out) != nil {
		return errors.New("invalid S3 result")
	}
	return nil
}
