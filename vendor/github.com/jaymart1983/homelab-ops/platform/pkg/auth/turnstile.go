package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const DefaultTurnstileVerifyURL = "https://challenges.cloudflare.com/turnstile/v0/siteverify"

// TurnstileVerifier validates a Cloudflare Turnstile response token.
type TurnstileVerifier interface {
	Verify(ctx context.Context, token, remoteIP string) error
}

// CloudflareTurnstileVerifier verifies Turnstile tokens against Cloudflare's siteverify API.
type CloudflareTurnstileVerifier struct {
	SecretKey  string
	VerifyURL  string
	HTTPClient *http.Client
}

// NewCloudflareTurnstileVerifier creates a Turnstile verifier backed by Cloudflare's API.
func NewCloudflareTurnstileVerifier(secretKey, verifyURL string, httpClient *http.Client) *CloudflareTurnstileVerifier {
	if strings.TrimSpace(verifyURL) == "" {
		verifyURL = DefaultTurnstileVerifyURL
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 5 * time.Second}
	}
	return &CloudflareTurnstileVerifier{
		SecretKey:  strings.TrimSpace(secretKey),
		VerifyURL:  strings.TrimSpace(verifyURL),
		HTTPClient: httpClient,
	}
}

// Verify posts token + secret (+ optional remoteIP) to Cloudflare siteverify.
func (c *CloudflareTurnstileVerifier) Verify(ctx context.Context, token, remoteIP string) error {
	token = strings.TrimSpace(token)
	if c == nil || c.SecretKey == "" || token == "" {
		return ErrTurnstileFailed
	}

	form := url.Values{
		"secret":   {c.SecretKey},
		"response": {token},
	}
	if ip := strings.TrimSpace(remoteIP); ip != "" {
		form.Set("remoteip", ip)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.VerifyURL, strings.NewReader(form.Encode()))
	if err != nil {
		return fmt.Errorf("%w: build request: %v", ErrTurnstileFailed, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("%w: siteverify request failed: %v", ErrTurnstileFailed, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%w: siteverify returned HTTP %d", ErrTurnstileFailed, resp.StatusCode)
	}

	var result struct {
		Success    bool     `json:"success"`
		ErrorCodes []string `json:"error-codes"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 64<<10)).Decode(&result); err != nil {
		return fmt.Errorf("%w: decode siteverify: %v", ErrTurnstileFailed, err)
	}
	if !result.Success {
		return fmt.Errorf("%w: %s", ErrTurnstileFailed, strings.Join(result.ErrorCodes, ","))
	}
	return nil
}
