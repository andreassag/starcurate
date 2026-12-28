package store

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

const (
	emptySHA256   = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	maxStateBytes = 32 * 1024 * 1024 // 32 MiB ceiling for state.json
)

// S3Config configures the pure-stdlib AWS SigV4 S3-compatible object store.
type S3Config struct {
	Endpoint   string
	Region     string
	Bucket     string
	Key        string
	AccessKey  string
	SecretKey  string
	PathStyle  bool
	HTTPClient *http.Client
	Now        func() time.Time
}

// S3Store persists State as a JSON object in S3-compatible Object Storage using SigV4.
type S3Store struct {
	cfg S3Config
}

// NewS3Store constructs an S3Store.
func NewS3Store(cfg S3Config) *S3Store {
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 30 * time.Second}
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Region == "" {
		cfg.Region = "fr-par"
	}
	cfg.Endpoint = strings.TrimRight(cfg.Endpoint, "/")
	cfg.Key = strings.TrimLeft(cfg.Key, "/")
	return &S3Store{cfg: cfg}
}

func (s *S3Store) objectURL() (string, string, error) {
	u, err := url.Parse(s.cfg.Endpoint)
	if err != nil {
		return "", "", fmt.Errorf("parse s3 endpoint: %w", err)
	}
	escapedKey := escapeS3Path(s.cfg.Key)
	if s.cfg.PathStyle {
		u.Path = strings.TrimRight(u.Path, "/") + "/" + url.PathEscape(s.cfg.Bucket) + "/" + escapedKey
	} else {
		u.Host = s.cfg.Bucket + "." + u.Host
		u.Path = strings.TrimRight(u.Path, "/") + "/" + escapedKey
	}
	return u.String(), u.Host, nil
}

// Load fetches state.json from S3, returning a fresh State if the object returns 404.
func (s *S3Store) Load(ctx context.Context) (*State, string, error) {
	targetURL, host, err := s.objectURL()
	if err != nil {
		return nil, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, "", fmt.Errorf("create s3 GET request: %w", err)
	}
	req.Host = host
	s.signRequest(req, emptySHA256, s.cfg.Now().UTC())

	resp, err := s.cfg.HTTPClient.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("s3 GET failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotFound {
		return NewState(), "", nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, "", fmt.Errorf("s3 GET status %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxStateBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("read s3 response: %w", err)
	}
	if len(body) > maxStateBytes {
		return nil, "", fmt.Errorf("s3 state exceeds %d bytes", maxStateBytes)
	}

	var st State
	if err := json.Unmarshal(body, &st); err != nil {
		return nil, "", fmt.Errorf("decode s3 state: %w", err)
	}
	return normalizeState(&st), resp.Header.Get("ETag"), nil
}

// Save uploads state.json to S3 using If-Match optimistic concurrency when expectedETag is non-empty.
func (s *S3Store) Save(ctx context.Context, state *State, expectedETag string) (string, error) {
	state = normalizeState(state)
	payload, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return "", fmt.Errorf("encode state: %w", err)
	}
	payload = append(payload, '\n')
	payloadHash := sha256Hex(payload)

	targetURL, host, err := s.objectURL()
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, targetURL, bytes.NewReader(payload))
	if err != nil {
		return "", fmt.Errorf("create s3 PUT request: %w", err)
	}
	req.Host = host
	req.ContentLength = int64(len(payload))
	req.Header.Set("Content-Type", "application/json")
	if expectedETag != "" {
		req.Header.Set("If-Match", expectedETag)
	}
	s.signRequest(req, payloadHash, s.cfg.Now().UTC())

	resp, err := s.cfg.HTTPClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("s3 PUT failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusPreconditionFailed {
		return "", ErrConflict
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return "", fmt.Errorf("s3 PUT status %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return resp.Header.Get("ETag"), nil
}

func (s *S3Store) signRequest(req *http.Request, payloadHash string, now time.Time) {
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")

	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)

	canonicalURI := req.URL.EscapedPath()
	if canonicalURI == "" {
		canonicalURI = "/"
	}
	canonicalQuery := canonicalQueryString(req.URL.Query())

	headerMap := map[string]string{
		"host":                 req.Host,
		"x-amz-content-sha256": payloadHash,
		"x-amz-date":           amzDate,
	}
	if ct := req.Header.Get("Content-Type"); ct != "" {
		headerMap["content-type"] = strings.TrimSpace(ct)
	}
	if im := req.Header.Get("If-Match"); im != "" {
		headerMap["if-match"] = strings.TrimSpace(im)
	}

	keys := make([]string, 0, len(headerMap))
	for k := range headerMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var canonicalHeaders strings.Builder
	for _, k := range keys {
		canonicalHeaders.WriteString(k)
		canonicalHeaders.WriteByte(':')
		canonicalHeaders.WriteString(headerMap[k])
		canonicalHeaders.WriteByte('\n')
	}
	signedHeaders := strings.Join(keys, ";")

	canonicalRequest := strings.Join([]string{
		req.Method,
		canonicalURI,
		canonicalQuery,
		canonicalHeaders.String(),
		signedHeaders,
		payloadHash,
	}, "\n")

	scope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, s.cfg.Region)
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		sha256Hex([]byte(canonicalRequest)),
	}, "\n")

	signingKey := deriveSigningKey(s.cfg.SecretKey, dateStamp, s.cfg.Region, "s3")
	signature := hex.EncodeToString(hmacSHA256(signingKey, stringToSign))
	authHeader := fmt.Sprintf(
		"AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		s.cfg.AccessKey,
		scope,
		signedHeaders,
		signature,
	)
	req.Header.Set("Authorization", authHeader)
}

func deriveSigningKey(secretKey, dateStamp, region, service string) []byte {
	kDate := hmacSHA256([]byte("AWS4"+secretKey), dateStamp)
	kRegion := hmacSHA256(kDate, region)
	kService := hmacSHA256(kRegion, service)
	return hmacSHA256(kService, "aws4_request")
}

func hmacSHA256(key []byte, data string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(data))
	return mac.Sum(nil)
}

func canonicalQueryString(q url.Values) string {
	if len(q) == 0 {
		return ""
	}
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		vals := append([]string(nil), q[k]...)
		sort.Strings(vals)
		for _, v := range vals {
			parts = append(parts, url.QueryEscape(k)+"="+url.QueryEscape(v))
		}
	}
	return strings.Join(parts, "&")
}

func escapeS3Path(key string) string {
	segs := strings.Split(key, "/")
	for i, seg := range segs {
		segs[i] = url.PathEscape(seg)
	}
	return strings.Join(segs, "/")
}
