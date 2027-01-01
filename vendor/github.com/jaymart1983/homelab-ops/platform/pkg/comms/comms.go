// Package comms provides a channel-agnostic two-way messaging router for SMS, Email,
// WhatsApp, and Signal with pluggable providers (Telnyx, Resend, SMTP, Signal REST API,
// Twilio, and a local log sink) plus normalized inbound webhook handlers.
package comms

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/smtp"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/jaymart1983/homelab-ops/platform/pkg/auth"
	"github.com/jaymart1983/homelab-ops/platform/pkg/config"
)

// Channel identifies a messaging transport.
type Channel string

const (
	ChannelSMS      Channel = "sms"
	ChannelEmail    Channel = "email"
	ChannelWhatsApp Channel = "whatsapp"
	ChannelSignal   Channel = "signal"
)

// OutboundMessage represents a message to dispatch through a configured provider.
type OutboundMessage struct {
	Channel   Channel  `json:"channel"`
	To        string   `json:"to"`
	Subject   string   `json:"subject,omitempty"`
	Body      string   `json:"body"`
	MediaURLs []string `json:"media_urls,omitempty"`
}

// InboundMessage is the normalized representation of a reply received via webhook.
type InboundMessage struct {
	ID         string    `json:"id"`
	Channel    Channel   `json:"channel"`
	Provider   string    `json:"provider"`
	From       string    `json:"from"`
	To         string    `json:"to"`
	Subject    string    `json:"subject,omitempty"`
	Body       string    `json:"body"`
	MediaURLs  []string  `json:"media_urls,omitempty"`
	ReceivedAt time.Time `json:"received_at"`
}

// Record stores an audit entry for an outbound or inbound message.
type Record struct {
	ID          string    `json:"id"`
	Direction   string    `json:"direction"` // "outbound" | "inbound"
	Channel     Channel   `json:"channel"`
	Provider    string    `json:"provider"`
	Peer        string    `json:"peer"`
	Subject     string    `json:"subject,omitempty"`
	Body        string    `json:"body"`
	ExternalID  string    `json:"external_id,omitempty"`
	Status      string    `json:"status"` // "sent", "received", "failed"
	ErrorDetail string    `json:"error_detail,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

// InboundHandler is invoked whenever a verified inbound SMS, Email, WhatsApp, or Signal message arrives.
type InboundHandler func(ctx context.Context, msg InboundMessage)

// Provider sends outbound messages for one or more channels.
type Provider interface {
	Name() string
	Send(ctx context.Context, msg OutboundMessage) (externalID string, err error)
}

type gmailStateEntry struct {
	UserID    string
	NextPath  string
	ExpiresAt time.Time
}

// Service orchestrates outbound delivery and inbound webhook routing.
type Service struct {
	cfg        *config.Config
	logger     *slog.Logger
	httpClient *http.Client

	mu           sync.RWMutex
	providers    map[Channel]Provider
	records      []*Record
	onInbound    []InboundHandler
	gmailLinks   map[string]*LinkedGmail
	gmailStates  map[string]gmailStateEntry
	seenGmailIDs map[string]bool
}

// NewService constructs a comms Service configured from pkg/config.
func NewService(cfg *config.Config, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	client := &http.Client{Timeout: 15 * time.Second}
	svc := &Service{
		cfg:          cfg,
		logger:       logger,
		httpClient:   client,
		providers:    make(map[Channel]Provider),
		gmailLinks:   make(map[string]*LinkedGmail),
		gmailStates:  make(map[string]gmailStateEntry),
		seenGmailIDs: make(map[string]bool),
	}

	// Wire SMS provider.
	switch cfg.CommsSMSProvider {
	case "telnyx":
		if cfg.TelnyxAPIKey != "" && cfg.TelnyxFromNumber != "" {
			p := &TelnyxProvider{APIKey: cfg.TelnyxAPIKey, FromNumber: cfg.TelnyxFromNumber, Client: client}
			svc.providers[ChannelSMS] = p
			svc.providers[ChannelWhatsApp] = p
		}
	case "twilio":
		if cfg.TwilioAccountSID != "" && cfg.TwilioAuthToken != "" && cfg.TwilioFromNumber != "" {
			svc.providers[ChannelSMS] = &TwilioProvider{
				AccountSID: cfg.TwilioAccountSID,
				AuthToken:  cfg.TwilioAuthToken,
				FromNumber: cfg.TwilioFromNumber,
				Client:     client,
			}
		}
	}
	if _, ok := svc.providers[ChannelSMS]; !ok {
		svc.providers[ChannelSMS] = &LogProvider{Logger: logger}
	}

	// Wire Email provider (defaults to All-in-One Telnyx Email API when configured).
	switch cfg.CommsEmailProvider {
	case "telnyx":
		if cfg.TelnyxAPIKey != "" {
			svc.providers[ChannelEmail] = &TelnyxEmailProvider{
				APIKey:    cfg.TelnyxAPIKey,
				FromEmail: cfg.TelnyxFromEmail,
				Client:    client,
			}
		}
	case "resend":
		if cfg.ResendAPIKey != "" {
			svc.providers[ChannelEmail] = &ResendProvider{
				APIKey:    cfg.ResendAPIKey,
				FromEmail: cfg.ResendFromEmail,
				Client:    client,
			}
		}
	case "smtp":
		if cfg.SMTPHost != "" {
			svc.providers[ChannelEmail] = &SMTPProvider{
				Host:      cfg.SMTPHost,
				Port:      cfg.SMTPPort,
				User:      cfg.SMTPUser,
				Pass:      cfg.SMTPPass,
				FromEmail: cfg.SMTPFromEmail,
			}
		}
	}
	if _, ok := svc.providers[ChannelEmail]; !ok {
		if cfg.TelnyxAPIKey != "" {
			svc.providers[ChannelEmail] = &TelnyxEmailProvider{
				APIKey:    cfg.TelnyxAPIKey,
				FromEmail: cfg.TelnyxFromEmail,
				Client:    client,
			}
		} else if cfg.ResendAPIKey != "" {
			svc.providers[ChannelEmail] = &ResendProvider{
				APIKey:    cfg.ResendAPIKey,
				FromEmail: cfg.ResendFromEmail,
				Client:    client,
			}
		} else {
			svc.providers[ChannelEmail] = &LogProvider{Logger: logger}
		}
	}

	// Wire Signal REST bridge if configured.
	if cfg.SignalAPIURL != "" && cfg.SignalFromNumber != "" {
		svc.providers[ChannelSignal] = &SignalProvider{
			APIURL:     cfg.SignalAPIURL,
			FromNumber: cfg.SignalFromNumber,
			Client:     client,
		}
	} else {
		svc.providers[ChannelSignal] = &LogProvider{Logger: logger}
	}
	if _, ok := svc.providers[ChannelWhatsApp]; !ok {
		svc.providers[ChannelWhatsApp] = &LogProvider{Logger: logger}
	}

	return svc
}

// SetProvider overrides the provider for a specific channel (useful for tests or custom adapters).
func (s *Service) SetProvider(ch Channel, p Provider) {
	s.mu.Lock()
	s.providers[ch] = p
	s.mu.Unlock()
}

// OnInbound registers a callback invoked whenever an inbound message arrives.
func (s *Service) OnInbound(h InboundHandler) {
	s.mu.Lock()
	s.onInbound = append(s.onInbound, h)
	s.mu.Unlock()
}

// ProviderStatus reports active provider names per channel (no secrets).
func (s *Service) ProviderStatus() map[Channel]string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[Channel]string, len(s.providers))
	for ch, p := range s.providers {
		out[ch] = p.Name()
	}
	return out
}

// Send dispatches an outbound message over the requested channel and records the audit entry.
func (s *Service) Send(ctx context.Context, msg OutboundMessage) (*Record, error) {
	if strings.TrimSpace(msg.To) == "" || strings.TrimSpace(msg.Body) == "" {
		return nil, errors.New("to and body are required")
	}
	s.mu.RLock()
	p, ok := s.providers[msg.Channel]
	s.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("unsupported channel %q", msg.Channel)
	}

	extID, err := p.Send(ctx, msg)
	rec := &Record{
		ID:         newID(),
		Direction:  "outbound",
		Channel:    msg.Channel,
		Provider:   p.Name(),
		Peer:       msg.To,
		Subject:    msg.Subject,
		Body:       msg.Body,
		ExternalID: extID,
		Status:     "sent",
		CreatedAt:  time.Now().UTC(),
	}
	if err != nil {
		rec.Status = "failed"
		rec.ErrorDetail = err.Error()
	}
	s.appendRecord(rec)
	return rec, err
}

// SimulateInbound injects an inbound message (used by webhooks and dev testing) and triggers callbacks.
func (s *Service) SimulateInbound(ctx context.Context, msg InboundMessage) *Record {
	if msg.ID == "" {
		msg.ID = newID()
	}
	if msg.ReceivedAt.IsZero() {
		msg.ReceivedAt = time.Now().UTC()
	}
	rec := &Record{
		ID:         msg.ID,
		Direction:  "inbound",
		Channel:    msg.Channel,
		Provider:   msg.Provider,
		Peer:       msg.From,
		Subject:    msg.Subject,
		Body:       msg.Body,
		Status:     "received",
		CreatedAt:  msg.ReceivedAt,
	}
	s.appendRecord(rec)

	s.mu.RLock()
	handlers := append([]InboundHandler(nil), s.onInbound...)
	s.mu.RUnlock()
	for _, h := range handlers {
		go h(context.WithoutCancel(ctx), msg)
	}
	return rec
}

// ListRecords returns recent outbound and inbound comms records (newest first).
func (s *Service) ListRecords(limit int) []*Record {
	s.mu.RLock()
	defer s.mu.RUnlock()
	n := len(s.records)
	if limit <= 0 || limit > n {
		limit = n
	}
	out := make([]*Record, 0, limit)
	for i := n - 1; i >= n-limit; i-- {
		cp := *s.records[i]
		out = append(out, &cp)
	}
	return out
}

func (s *Service) appendRecord(rec *Record) {
	s.mu.Lock()
	s.records = append(s.records, rec)
	if len(s.records) > 500 {
		s.records = s.records[len(s.records)-500:]
	}
	s.mu.Unlock()
}

// RegisterRoutes mounts authenticated management endpoints and signature-checked inbound webhooks.
func (s *Service) RegisterRoutes(mux *http.ServeMux, authSvc *auth.Service) {
	mux.Handle("GET /api/comms/status", authSvc.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"providers": s.ProviderStatus(),
			"records":   s.ListRecords(50),
		})
	})))

	mux.Handle("POST /api/comms/send", authSvc.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFromContext(r.Context())
		var req OutboundMessage
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		var (
			rec *Record
			err error
		)
		if req.Channel == ChannelEmail && u != nil {
			rec, err = s.SendEmailAsUser(r.Context(), u.ID, req)
		} else {
			rec, err = s.Send(r.Context(), req)
		}
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"record": rec, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusCreated, rec)
	})))

	s.registerGmailRoutes(mux, authSvc)

	// Inbound SMS / WhatsApp webhook (Telnyx JSON or Twilio form-encoded).
	mux.HandleFunc("POST /webhooks/comms/sms", s.handleInboundSMS)

	// Inbound Email webhook (Resend / Svix JSON or generic inbound email JSON).
	mux.HandleFunc("POST /webhooks/comms/email", s.handleInboundEmail)

	// Inbound Signal webhook (signal-cli-rest-api).
	mux.HandleFunc("POST /webhooks/comms/signal", s.handleInboundSignal)
}

func (s *Service) handleInboundSMS(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "read error", http.StatusBadRequest)
		return
	}

	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.Contains(ct, "application/x-www-form-urlencoded") {
		// Twilio form-encoded webhook.
		vals, err := url.ParseQuery(string(body))
		if err != nil {
			http.Error(w, "invalid form", http.StatusBadRequest)
			return
		}
		from := vals.Get("From")
		to := vals.Get("To")
		text := vals.Get("Body")
		if from == "" || text == "" {
			http.Error(w, "missing fields", http.StatusBadRequest)
			return
		}
		s.SimulateInbound(r.Context(), InboundMessage{
			Channel:  ChannelSMS,
			Provider: "twilio",
			From:     from,
			To:       to,
			Body:     text,
		})
		w.Header().Set("Content-Type", "text/xml; charset=utf-8")
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><Response></Response>`))
		return
	}

	// Telnyx JSON webhook (message.received).
	if s.cfg.TelnyxPublicKey != "" {
		if !verifyTelnyxEd25519(r, body, s.cfg.TelnyxPublicKey) {
			http.Error(w, "invalid telnyx signature", http.StatusUnauthorized)
			return
		}
	} else if s.cfg.TelnyxWebhookSecret != "" {
		sig := r.Header.Get("X-Telnyx-Webhook-Secret")
		if sig != "" && !hmac.Equal([]byte(sig), []byte(s.cfg.TelnyxWebhookSecret)) {
			http.Error(w, "invalid webhook secret", http.StatusUnauthorized)
			return
		}
	}
	var payload struct {
		Data struct {
			EventType string `json:"event_type"`
			Payload   struct {
				Type string `json:"type"` // "SMS" or "MMS" or "WHATSAPP"
				From struct {
					PhoneNumber string `json:"phone_number"`
				} `json:"from"`
				To []struct {
					PhoneNumber string `json:"phone_number"`
				} `json:"to"`
				Text  string `json:"text"`
				Media []struct {
					URL string `json:"url"`
				} `json:"media"`
			} `json:"payload"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	if payload.Data.EventType != "" && payload.Data.EventType != "message.received" {
		w.WriteHeader(http.StatusOK)
		return
	}
	from := payload.Data.Payload.From.PhoneNumber
	text := payload.Data.Payload.Text
	if from == "" && text == "" {
		w.WriteHeader(http.StatusOK)
		return
	}
	var to string
	if len(payload.Data.Payload.To) > 0 {
		to = payload.Data.Payload.To[0].PhoneNumber
	}
	var mediaURLs []string
	for _, m := range payload.Data.Payload.Media {
		if m.URL != "" {
			mediaURLs = append(mediaURLs, m.URL)
		}
	}
	ch := ChannelSMS
	if strings.EqualFold(payload.Data.Payload.Type, "whatsapp") {
		ch = ChannelWhatsApp
	}
	s.SimulateInbound(r.Context(), InboundMessage{
		Channel:   ch,
		Provider:  "telnyx",
		From:      from,
		To:        to,
		Body:      text,
		MediaURLs: mediaURLs,
	})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Service) handleInboundEmail(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		http.Error(w, "read error", http.StatusBadRequest)
		return
	}

	// Verify Telnyx Ed25519 signature if present or configured.
	if s.cfg.TelnyxPublicKey != "" && r.Header.Get("telnyx-signature-ed25519") != "" {
		if !verifyTelnyxEd25519(r, body, s.cfg.TelnyxPublicKey) {
			http.Error(w, "invalid telnyx signature", http.StatusUnauthorized)
			return
		}
	} else if s.cfg.ResendWebhookSecret != "" && r.Header.Get("svix-signature") != "" {
		if !verifySvixOrBearer(r, body, s.cfg.ResendWebhookSecret) {
			http.Error(w, "invalid webhook signature", http.StatusUnauthorized)
			return
		}
	}

	// 1. Check for Telnyx native email.received webhook envelope.
	var telnyxEnv struct {
		Data struct {
			EventType string `json:"event_type"`
			Payload   struct {
				From struct {
					Email string `json:"email"`
				} `json:"from"`
				To []struct {
					Email string `json:"email"`
				} `json:"to"`
				Subject   string `json:"subject"`
				ReplyText string `json:"reply_text"`
				TextBody  string `json:"text_body"`
			} `json:"payload"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &telnyxEnv); err == nil && telnyxEnv.Data.EventType != "" {
		if telnyxEnv.Data.EventType != "email.received" {
			w.WriteHeader(http.StatusOK)
			return
		}
		text := strings.TrimSpace(telnyxEnv.Data.Payload.ReplyText)
		if text == "" {
			text = strings.TrimSpace(telnyxEnv.Data.Payload.TextBody)
		}
		var to string
		if len(telnyxEnv.Data.Payload.To) > 0 {
			to = telnyxEnv.Data.Payload.To[0].Email
		}
		if telnyxEnv.Data.Payload.From.Email != "" && text != "" {
			s.SimulateInbound(r.Context(), InboundMessage{
				Channel:  ChannelEmail,
				Provider: "telnyx",
				From:     telnyxEnv.Data.Payload.From.Email,
				To:       to,
				Subject:  telnyxEnv.Data.Payload.Subject,
				Body:     text,
			})
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}

	// 2. Resend / generic inbound JSON fallback.
	var payload struct {
		Type string `json:"type"`
		Data struct {
			From    string   `json:"from"`
			To      []string `json:"to"`
			Subject string   `json:"subject"`
			Text    string   `json:"text"`
		} `json:"data"`
		From    string `json:"from"`
		To      string `json:"to"`
		Subject string `json:"subject"`
		Text    string `json:"text"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	from := payload.Data.From
	text := payload.Data.Text
	subject := payload.Data.Subject
	var to string
	if len(payload.Data.To) > 0 {
		to = payload.Data.To[0]
	}
	if from == "" {
		from = payload.From
		to = payload.To
		subject = payload.Subject
		text = payload.Text
	}
	if from == "" || strings.TrimSpace(text) == "" {
		w.WriteHeader(http.StatusOK)
		return
	}
	s.SimulateInbound(r.Context(), InboundMessage{
		Channel:  ChannelEmail,
		Provider: "resend",
		From:     from,
		To:       to,
		Subject:  subject,
		Body:     text,
	})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Service) handleInboundSignal(w http.ResponseWriter, r *http.Request) {
	if s.cfg.SignalWebhookSecret != "" {
		got := r.Header.Get("X-Signal-Webhook-Secret")
		if !hmac.Equal([]byte(got), []byte(s.cfg.SignalWebhookSecret)) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
	}
	var payload struct {
		Envelope struct {
			SourceNumber string `json:"sourceNumber"`
			DataMessage  struct {
				Message string `json:"message"`
			} `json:"dataMessage"`
		} `json:"envelope"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&payload); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	if payload.Envelope.SourceNumber == "" || strings.TrimSpace(payload.Envelope.DataMessage.Message) == "" {
		w.WriteHeader(http.StatusOK)
		return
	}
	s.SimulateInbound(r.Context(), InboundMessage{
		Channel:  ChannelSignal,
		Provider: "signal",
		From:     payload.Envelope.SourceNumber,
		To:       s.cfg.SignalFromNumber,
		Body:     payload.Envelope.DataMessage.Message,
	})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// verifySvixOrBearer verifies a Resend/Svix HMAC-SHA256 webhook signature (or shared X-Webhook-Secret).
func verifySvixOrBearer(r *http.Request, body []byte, secret string) bool {
	if hdr := r.Header.Get("X-Webhook-Secret"); hdr != "" {
		return hmac.Equal([]byte(hdr), []byte(secret))
	}
	svixID := r.Header.Get("svix-id")
	svixTS := r.Header.Get("svix-timestamp")
	svixSig := r.Header.Get("svix-signature")
	if svixID == "" || svixTS == "" || svixSig == "" {
		return false
	}
	rawSecret := strings.TrimPrefix(secret, "whsec_")
	keyBytes, err := base64.StdEncoding.DecodeString(rawSecret)
	if err != nil {
		keyBytes = []byte(secret)
	}
	mac := hmac.New(sha256.New, keyBytes)
	mac.Write([]byte(svixID + "." + svixTS + "."))
	mac.Write(body)
	expected := "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil))
	for _, part := range strings.Split(svixSig, " ") {
		if hmac.Equal([]byte(strings.TrimSpace(part)), []byte(expected)) {
			return true
		}
	}
	return false
}

// verifyTelnyxEd25519 verifies Telnyx's standard Ed25519 webhook signature over "{timestamp}|{raw_body}".
func verifyTelnyxEd25519(r *http.Request, body []byte, publicKeyB64 string) bool {
	sigB64 := strings.TrimSpace(r.Header.Get("telnyx-signature-ed25519"))
	ts := strings.TrimSpace(r.Header.Get("telnyx-timestamp"))
	if sigB64 == "" || ts == "" {
		return false
	}
	pub, err := base64.StdEncoding.DecodeString(strings.TrimSpace(publicKeyB64))
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return false
	}
	sig, err := base64.StdEncoding.DecodeString(sigB64)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return false
	}
	msg := append([]byte(ts+"|"), body...)
	return ed25519.Verify(ed25519.PublicKey(pub), msg, sig)
}

// --- Built-in Providers ---

// TelnyxEmailProvider sends transactional emails via the Telnyx v2 Email API (/v2/email_messages).
type TelnyxEmailProvider struct {
	APIKey    string
	FromEmail string
	Client    *http.Client
	BaseURL   string
}

func (p *TelnyxEmailProvider) Name() string { return "telnyx" }
func (p *TelnyxEmailProvider) Send(ctx context.Context, msg OutboundMessage) (string, error) {
	base := p.BaseURL
	if base == "" {
		base = "https://api.telnyx.com"
	}
	if strings.TrimSpace(p.FromEmail) == "" {
		return "", errors.New("TELNYX_FROM_EMAIL is required to send via Telnyx Email API")
	}
	subject := msg.Subject
	if subject == "" {
		subject = "New notification"
	}
	payload := map[string]any{
		"from":      p.FromEmail,
		"to":        []string{msg.To},
		"subject":   subject,
		"text_body": msg.Body,
	}
	buf, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v2/email_messages", bytes.NewReader(buf))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+p.APIKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.Client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("telnyx email http %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	var out struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(respBody, &out)
	return out.Data.ID, nil
}

// LogProvider logs outbound messages locally without hitting external APIs (ideal for dev/tests).
type LogProvider struct {
	Logger *slog.Logger
}

func (p *LogProvider) Name() string { return "log" }
func (p *LogProvider) Send(_ context.Context, msg OutboundMessage) (string, error) {
	if p.Logger != nil {
		p.Logger.Info("comms.log.send", "channel", msg.Channel, "to", msg.To, "subject", msg.Subject)
	}
	return "log_" + newID()[:12], nil
}

// TelnyxProvider sends SMS and WhatsApp messages via the Telnyx v2 REST API.
type TelnyxProvider struct {
	APIKey     string
	FromNumber string
	Client     *http.Client
	BaseURL    string
}

func (p *TelnyxProvider) Name() string { return "telnyx" }
func (p *TelnyxProvider) Send(ctx context.Context, msg OutboundMessage) (string, error) {
	base := p.BaseURL
	if base == "" {
		base = "https://api.telnyx.com"
	}
	payload := map[string]any{
		"from": p.FromNumber,
		"to":   msg.To,
		"text": msg.Body,
	}
	if len(msg.MediaURLs) > 0 {
		payload["media_urls"] = msg.MediaURLs
	}
	buf, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v2/messages", bytes.NewReader(buf))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+p.APIKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.Client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("telnyx http %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	var out struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(respBody, &out)
	return out.Data.ID, nil
}

// ResendProvider sends transactional & reply-capable emails via the Resend REST API.
type ResendProvider struct {
	APIKey    string
	FromEmail string
	Client    *http.Client
	BaseURL   string
}

func (p *ResendProvider) Name() string { return "resend" }
func (p *ResendProvider) Send(ctx context.Context, msg OutboundMessage) (string, error) {
	base := p.BaseURL
	if base == "" {
		base = "https://api.resend.com"
	}
	from := p.FromEmail
	if from == "" {
		from = "onboarding@resend.dev"
	}
	subject := msg.Subject
	if subject == "" {
		subject = "New notification"
	}
	payload := map[string]any{
		"from":    from,
		"to":      []string{msg.To},
		"subject": subject,
		"text":    msg.Body,
	}
	buf, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/emails", bytes.NewReader(buf))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+p.APIKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.Client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("resend http %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	var out struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(respBody, &out)
	return out.ID, nil
}

// SMTPProvider sends plain-text emails via standard SMTP.
type SMTPProvider struct {
	Host      string
	Port      string
	User      string
	Pass      string
	FromEmail string
}

func (p *SMTPProvider) Name() string { return "smtp" }
func (p *SMTPProvider) Send(_ context.Context, msg OutboundMessage) (string, error) {
	port := p.Port
	if port == "" {
		port = "587"
	}
	from := p.FromEmail
	if from == "" {
		from = p.User
	}
	subject := msg.Subject
	if subject == "" {
		subject = "New notification"
	}
	raw := "From: " + from + "\r\nTo: " + msg.To + "\r\nSubject: " + subject + "\r\n\r\n" + msg.Body
	var a smtp.Auth
	if p.User != "" {
		a = smtp.PlainAuth("", p.User, p.Pass, p.Host)
	}
	if err := smtp.SendMail(p.Host+":"+port, a, from, []string{msg.To}, []byte(raw)); err != nil {
		return "", err
	}
	return "smtp_" + newID()[:12], nil
}

// SignalProvider sends Signal messages via a self-hosted signal-cli-rest-api container.
type SignalProvider struct {
	APIURL     string
	FromNumber string
	Client     *http.Client
}

func (p *SignalProvider) Name() string { return "signal" }
func (p *SignalProvider) Send(ctx context.Context, msg OutboundMessage) (string, error) {
	payload := map[string]any{
		"message":    msg.Body,
		"number":     p.FromNumber,
		"recipients": []string{msg.To},
	}
	buf, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.APIURL+"/v2/send", bytes.NewReader(buf))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.Client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return "", fmt.Errorf("signal http %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	return "sig_" + newID()[:12], nil
}

// TwilioProvider sends SMS messages via Twilio REST API.
type TwilioProvider struct {
	AccountSID string
	AuthToken  string
	FromNumber string
	Client     *http.Client
	BaseURL    string
}

func (p *TwilioProvider) Name() string { return "twilio" }
func (p *TwilioProvider) Send(ctx context.Context, msg OutboundMessage) (string, error) {
	base := p.BaseURL
	if base == "" {
		base = "https://api.twilio.com"
	}
	form := url.Values{}
	form.Set("From", p.FromNumber)
	form.Set("To", msg.To)
	form.Set("Body", msg.Body)
	endpoint := fmt.Sprintf("%s/2010-04-01/Accounts/%s/Messages.json", base, p.AccountSID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.SetBasicAuth(p.AccountSID, p.AuthToken)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := p.Client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("twilio http %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	var out struct {
		SID string `json:"sid"`
	}
	_ = json.Unmarshal(respBody, &out)
	return out.SID, nil
}

func newID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
