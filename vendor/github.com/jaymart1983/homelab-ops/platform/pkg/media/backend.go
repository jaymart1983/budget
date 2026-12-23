package media

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Backend abstracts binary object storage so the same app runs on Unraid/local disks
// OR stateless cloud containers backed by Cloudflare R2 / AWS S3 / MinIO.
type Backend interface {
	Put(ctx context.Context, key string, contentType string, data []byte) error
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	Delete(ctx context.Context, key string) error
}

// LocalBackend stores objects safely under a fixed root directory using server-generated keys.
type LocalBackend struct {
	baseDir string
}

// NewLocalBackend initializes a local filesystem storage backend under baseDir.
func NewLocalBackend(baseDir string) (*LocalBackend, error) {
	abs, err := filepath.Abs(baseDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(abs, 0o750); err != nil {
		return nil, err
	}
	return &LocalBackend{baseDir: abs}, nil
}

func (l *LocalBackend) safePath(key string) (string, error) {
	clean := filepath.Clean(strings.TrimLeft(key, "/\\"))
	if clean == "." || strings.Contains(clean, "..") {
		return "", errors.New("invalid storage key")
	}
	full := filepath.Join(l.baseDir, clean)
	if !strings.HasPrefix(full, l.baseDir+string(os.PathSeparator)) {
		return "", errors.New("storage path escape blocked")
	}
	return full, nil
}

func (l *LocalBackend) Put(_ context.Context, key, _ string, data []byte) error {
	full, err := l.safePath(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
		return err
	}
	return os.WriteFile(full, data, 0o640)
}

func (l *LocalBackend) Get(_ context.Context, key string) (io.ReadCloser, error) {
	full, err := l.safePath(key)
	if err != nil {
		return nil, err
	}
	return os.Open(full)
}

func (l *LocalBackend) Delete(_ context.Context, key string) error {
	full, err := l.safePath(key)
	if err != nil {
		return err
	}
	err = os.Remove(full)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// S3Config configures S3Backend for Cloudflare R2, AWS S3, MinIO, or any SigV4 object store.
type S3Config struct {
	Endpoint        string // e.g. https://<accountid>.r2.cloudflarestorage.com or https://s3.us-east-1.amazonaws.com
	Region          string // "auto" for Cloudflare R2, or AWS region
	Bucket          string
	AccessKeyID     string
	SecretAccessKey string
	PathStyle       bool
	HTTPClient      *http.Client
}

// S3Backend is a zero-dependency pure-Go AWS SigV4 client compatible with Cloudflare R2, AWS S3, and MinIO.
type S3Backend struct {
	cfg    S3Config
	client *http.Client
	nowFn  func() time.Time
}

// NewS3Backend validates cfg and constructs an S3/R2 storage backend.
func NewS3Backend(cfg S3Config) (*S3Backend, error) {
	if cfg.Endpoint == "" || cfg.Bucket == "" || cfg.AccessKeyID == "" || cfg.SecretAccessKey == "" {
		return nil, errors.New("S3Backend requires Endpoint, Bucket, AccessKeyID, and SecretAccessKey")
	}
	if cfg.Region == "" {
		cfg.Region = "auto"
	}
	cl := cfg.HTTPClient
	if cl == nil {
		cl = &http.Client{Timeout: 30 * time.Second}
	}
	return &S3Backend{
		cfg:    cfg,
		client: cl,
		nowFn:  func() time.Time { return time.Now().UTC() },
	}, nil
}

func (s *S3Backend) objectURL(key string) (string, string, error) {
	base, err := url.Parse(strings.TrimRight(s.cfg.Endpoint, "/"))
	if err != nil {
		return "", "", err
	}
	cleanKey := strings.TrimLeft(key, "/")
	var reqPath string
	if s.cfg.PathStyle {
		reqPath = "/" + s.cfg.Bucket + "/" + cleanKey
	} else {
		base.Host = s.cfg.Bucket + "." + base.Host
		reqPath = "/" + cleanKey
	}
	base.Path = reqPath
	return base.String(), reqPath, nil
}

func (s *S3Backend) signAndDo(ctx context.Context, method, key, contentType string, payload []byte) (*http.Response, error) {
	targetURL, canonicalURI, err := s.objectURL(key)
	if err != nil {
		return nil, err
	}
	var bodyReader io.Reader
	if len(payload) > 0 {
		bodyReader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, targetURL, bodyReader)
	if err != nil {
		return nil, err
	}

	now := s.nowFn().UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	payloadSum := sha256.Sum256(payload)
	payloadHash := hex.EncodeToString(payloadSum[:])

	req.Header.Set("Host", req.URL.Host)
	req.Header.Set("x-amz-content-sha256", payloadHash)
	req.Header.Set("x-amz-date", amzDate)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}

	canonicalHeaders := fmt.Sprintf("host:%s\nx-amz-content-sha256:%s\nx-amz-date:%s\n", req.URL.Host, payloadHash, amzDate)
	signedHeaders := "host;x-amz-content-sha256;x-amz-date"
	canonicalRequest := strings.Join([]string{
		method,
		canonicalURI,
		"",
		canonicalHeaders,
		signedHeaders,
		payloadHash,
	}, "\n")

	credScope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, s.cfg.Region)
	crHash := sha256.Sum256([]byte(canonicalRequest))
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		credScope,
		hex.EncodeToString(crHash[:]),
	}, "\n")

	kDate := hmacSHA256([]byte("AWS4"+s.cfg.SecretAccessKey), dateStamp)
	kRegion := hmacSHA256(kDate, s.cfg.Region)
	kService := hmacSHA256(kRegion, "s3")
	kSigning := hmacSHA256(kService, "aws4_request")
	signature := hex.EncodeToString(hmacSHA256(kSigning, stringToSign))

	authHeader := fmt.Sprintf(
		"AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		s.cfg.AccessKeyID, credScope, signedHeaders, signature,
	)
	req.Header.Set("Authorization", authHeader)
	return s.client.Do(req)
}

func hmacSHA256(key []byte, data string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(data))
	return mac.Sum(nil)
}

func (s *S3Backend) Put(ctx context.Context, key, contentType string, data []byte) error {
	resp, err := s.signAndDo(ctx, http.MethodPut, key, contentType, data)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("s3 PUT %s returned HTTP %d", key, resp.StatusCode)
	}
	return nil
}

func (s *S3Backend) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	resp, err := s.signAndDo(ctx, http.MethodGet, key, "", nil)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNotFound {
		_ = resp.Body.Close()
		return nil, os.ErrNotExist
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("s3 GET %s returned HTTP %d", key, resp.StatusCode)
	}
	return resp.Body, nil
}

func (s *S3Backend) Delete(ctx context.Context, key string) error {
	resp, err := s.signAndDo(ctx, http.MethodDelete, key, "", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound && (resp.StatusCode < 200 || resp.StatusCode >= 300) {
		return fmt.Errorf("s3 DELETE %s returned HTTP %d", key, resp.StatusCode)
	}
	return nil
}
