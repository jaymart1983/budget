package comms

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jaymart1983/homelab-ops/platform/pkg/auth"
	"github.com/jaymart1983/homelab-ops/platform/pkg/security"
)

// LinkedGmail represents a user's OAuth-connected Gmail account (e.g. user@example.com)
// used for sending and receiving emails directly from their own Gmail address.
type LinkedGmail struct {
	UserID       string    `json:"user_id"`
	Email        string    `json:"email"`
	AccessToken  string    `json:"-"`
	RefreshToken string    `json:"-"`
	ExpiresAt    time.Time `json:"expires_at"`
	ConnectedAt  time.Time `json:"connected_at"`
}

// GetLinkedGmail returns the user's connected Gmail metadata (tokens stripped).
func (s *Service) GetLinkedGmail(userID string) (*LinkedGmail, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	g, ok := s.gmailLinks[userID]
	if !ok {
		return nil, false
	}
	cp := *g
	cp.AccessToken = ""
	cp.RefreshToken = ""
	return &cp, true
}

// DisconnectGmail removes a user's linked Gmail account.
func (s *Service) DisconnectGmail(userID string) {
	s.mu.Lock()
	delete(s.gmailLinks, userID)
	s.mu.Unlock()
}

// SendEmailAsUser sends an email via the user's linked Gmail account if connected,
// otherwise falls back seamlessly to the app's configured Email provider (e.g. Telnyx).
func (s *Service) SendEmailAsUser(ctx context.Context, userID string, msg OutboundMessage) (*Record, error) {
	msg.Channel = ChannelEmail
	s.mu.RLock()
	g, hasGmail := s.gmailLinks[userID]
	s.mu.RUnlock()

	if !hasGmail || g == nil || g.RefreshToken == "" {
		return s.Send(ctx, msg)
	}

	extID, err := s.sendViaGmailAPI(ctx, userID, msg)
	rec := &Record{
		ID:         newID(),
		Direction:  "outbound",
		Channel:    ChannelEmail,
		Provider:   "gmail:" + g.Email,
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

func (s *Service) ensureGmailAccessToken(ctx context.Context, userID string) (string, string, error) {
	s.mu.RLock()
	g, ok := s.gmailLinks[userID]
	if !ok {
		s.mu.RUnlock()
		return "", "", errors.New("gmail account not connected")
	}
	tok := g.AccessToken
	email := g.Email
	refresh := g.RefreshToken
	exp := g.ExpiresAt
	s.mu.RUnlock()

	if tok != "" && time.Now().Add(60*time.Second).Before(exp) {
		return tok, email, nil
	}
	if refresh == "" {
		return "", "", errors.New("missing gmail refresh token")
	}

	form := url.Values{
		"client_id":     {s.cfg.GoogleClientID},
		"client_secret": {s.cfg.GoogleClientSecret},
		"refresh_token": {refresh},
		"grant_type":    {"refresh_token"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://oauth2.googleapis.com/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode >= 300 {
		return "", "", fmt.Errorf("gmail token refresh http %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.AccessToken == "" {
		return "", "", errors.New("invalid gmail token refresh response")
	}
	newExp := time.Now().UTC().Add(time.Duration(out.ExpiresIn) * time.Second)
	s.mu.Lock()
	if cur, exists := s.gmailLinks[userID]; exists {
		cur.AccessToken = out.AccessToken
		cur.ExpiresAt = newExp
	}
	s.mu.Unlock()
	return out.AccessToken, email, nil
}

func (s *Service) sendViaGmailAPI(ctx context.Context, userID string, msg OutboundMessage) (string, error) {
	accessToken, fromEmail, err := s.ensureGmailAccessToken(ctx, userID)
	if err != nil {
		return "", err
	}
	subject := msg.Subject
	if subject == "" {
		subject = "New message"
	}
	rawMIME := fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n%s",
		fromEmail, msg.To, subject, msg.Body)
	encoded := base64.RawURLEncoding.EncodeToString([]byte(rawMIME))

	payload, _ := json.Marshal(map[string]string{"raw": encoded})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://gmail.googleapis.com/gmail/v1/users/me/messages/send", bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("gmail send http %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	var out struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(respBody, &out)
	return out.ID, nil
}

// PollLinkedGmailReplies polls all linked Gmail accounts for unread inbox messages from the last day
// and emits newly discovered replies through OnInbound handlers.
func (s *Service) PollLinkedGmailReplies(ctx context.Context) error {
	s.mu.RLock()
	userIDs := make([]string, 0, len(s.gmailLinks))
	for uid := range s.gmailLinks {
		userIDs = append(userIDs, uid)
	}
	s.mu.RUnlock()

	for _, uid := range userIDs {
		tok, toEmail, err := s.ensureGmailAccessToken(ctx, uid)
		if err != nil {
			continue
		}
		listReq, _ := http.NewRequestWithContext(ctx, http.MethodGet,
			"https://gmail.googleapis.com/gmail/v1/users/me/messages?maxResults=10&q=is:unread+in:inbox+newer_than:1d", nil)
		listReq.Header.Set("Authorization", "Bearer "+tok)
		resp, err := s.httpClient.Do(listReq)
		if err != nil {
			continue
		}
		var list struct {
			Messages []struct {
				ID string `json:"id"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<18)).Decode(&list)
		_ = resp.Body.Close()

		for _, m := range list.Messages {
			s.mu.Lock()
			if s.seenGmailIDs[m.ID] {
				s.mu.Unlock()
				continue
			}
			s.seenGmailIDs[m.ID] = true
			s.mu.Unlock()

			msgReq, _ := http.NewRequestWithContext(ctx, http.MethodGet,
				"https://gmail.googleapis.com/gmail/v1/users/me/messages/"+url.PathEscape(m.ID)+"?format=metadata&metadataHeaders=From&metadataHeaders=Subject", nil)
			msgReq.Header.Set("Authorization", "Bearer "+tok)
			mResp, err := s.httpClient.Do(msgReq)
			if err != nil {
				continue
			}
			var detail struct {
				Snippet string `json:"snippet"`
				Payload struct {
					Headers []struct {
						Name  string `json:"name"`
						Value string `json:"value"`
					} `json:"headers"`
				} `json:"payload"`
			}
			_ = json.NewDecoder(io.LimitReader(mResp.Body, 1<<18)).Decode(&detail)
			_ = mResp.Body.Close()

			var fromHdr, subjHdr string
			for _, h := range detail.Payload.Headers {
				if strings.EqualFold(h.Name, "From") {
					fromHdr = extractEmailAddress(h.Value)
				} else if strings.EqualFold(h.Name, "Subject") {
					subjHdr = h.Value
				}
			}
			if fromHdr != "" && strings.TrimSpace(detail.Snippet) != "" {
				s.SimulateInbound(ctx, InboundMessage{
					ID:       "gmail_" + m.ID,
					Channel:  ChannelEmail,
					Provider: "gmail",
					From:     fromHdr,
					To:       toEmail,
					Subject:  subjHdr,
					Body:     detail.Snippet,
				})
			}
		}
	}
	return nil
}

func extractEmailAddress(raw string) string {
	s := strings.TrimSpace(raw)
	if start := strings.LastIndex(s, "<"); start != -1 {
		if end := strings.Index(s[start+1:], ">"); end != -1 {
			return strings.ToLower(strings.TrimSpace(s[start+1 : start+1+end]))
		}
	}
	return strings.ToLower(s)
}

func (s *Service) registerGmailRoutes(mux *http.ServeMux, authSvc *auth.Service) {
	mux.Handle("GET /api/comms/gmail/status", authSvc.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFromContext(r.Context())
		g, ok := s.GetLinkedGmail(u.ID)
		writeJSON(w, http.StatusOK, map[string]any{
			"connected":    ok,
			"account":      g,
			"oauth_ready":  s.cfg.GoogleClientID != "" && s.cfg.GoogleClientSecret != "",
			"callback_url": s.cfg.PublicOrigin + "/api/comms/gmail/callback",
		})
	})))

	mux.Handle("GET /api/comms/gmail/connect", authSvc.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFromContext(r.Context())
		if s.cfg.GoogleClientID == "" || s.cfg.GoogleClientSecret == "" {
			http.Error(w, "Google OAuth client not configured", http.StatusServiceUnavailable)
			return
		}
		state, err := security.RandomToken("gm_", 24)
		if err != nil {
			http.Error(w, "state error", http.StatusInternalServerError)
			return
		}
		nextPath := security.SafeNextPath(r.URL.Query().Get("next"))
		if nextPath == "/" {
			nextPath = "/settings"
		}
		s.mu.Lock()
		s.gmailStates[security.HashToken(s.cfg.SessionKey, state)] = gmailStateEntry{
			UserID:    u.ID,
			NextPath:  nextPath,
			ExpiresAt: time.Now().UTC().Add(10 * time.Minute),
		}
		s.mu.Unlock()

		q := url.Values{
			"client_id":     {s.cfg.GoogleClientID},
			"redirect_uri":  {s.cfg.PublicOrigin + "/api/comms/gmail/callback"},
			"response_type": {"code"},
			"scope":         {"openid email https://www.googleapis.com/auth/gmail.send https://www.googleapis.com/auth/gmail.readonly"},
			"access_type":   {"offline"},
			"prompt":        {"consent select_account"},
			"state":         {state},
		}
		http.Redirect(w, r, "https://accounts.google.com/o/oauth2/v2/auth?"+q.Encode(), http.StatusFound)
	})))

	mux.Handle("GET /api/comms/gmail/callback", authSvc.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFromContext(r.Context())
		state := strings.TrimSpace(r.URL.Query().Get("state"))
		code := strings.TrimSpace(r.URL.Query().Get("code"))
		if state == "" || code == "" {
			http.Error(w, "missing oauth code or state", http.StatusBadRequest)
			return
		}
		h := security.HashToken(s.cfg.SessionKey, state)
		s.mu.Lock()
		st, ok := s.gmailStates[h]
		if ok {
			delete(s.gmailStates, h)
		}
		s.mu.Unlock()
		if !ok || st.UserID != u.ID || time.Now().After(st.ExpiresAt) {
			http.Error(w, "invalid or expired state", http.StatusBadRequest)
			return
		}

		form := url.Values{
			"code":          {code},
			"client_id":     {s.cfg.GoogleClientID},
			"client_secret": {s.cfg.GoogleClientSecret},
			"redirect_uri":  {s.cfg.PublicOrigin + "/api/comms/gmail/callback"},
			"grant_type":    {"authorization_code"},
		}
		tokReq, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, "https://oauth2.googleapis.com/token", strings.NewReader(form.Encode()))
		tokReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		tokResp, err := s.httpClient.Do(tokReq)
		if err != nil {
			http.Error(w, "token exchange failed", http.StatusBadGateway)
			return
		}
		defer func() { _ = tokResp.Body.Close() }()
		var tokData struct {
			AccessToken  string `json:"access_token"`
			RefreshToken string `json:"refresh_token"`
			ExpiresIn    int    `json:"expires_in"`
		}
		if err := json.NewDecoder(io.LimitReader(tokResp.Body, 1<<16)).Decode(&tokData); err != nil || tokData.AccessToken == "" {
			http.Error(w, "invalid token response", http.StatusBadGateway)
			return
		}

		// Resolve connected Gmail address via userinfo.
		uiReq, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, "https://www.googleapis.com/oauth2/v2/userinfo", nil)
		uiReq.Header.Set("Authorization", "Bearer "+tokData.AccessToken)
		uiResp, err := s.httpClient.Do(uiReq)
		email := u.Email
		if err == nil {
			var ui struct {
				Email string `json:"email"`
			}
			_ = json.NewDecoder(io.LimitReader(uiResp.Body, 1<<16)).Decode(&ui)
			_ = uiResp.Body.Close()
			if ui.Email != "" {
				email = strings.ToLower(strings.TrimSpace(ui.Email))
			}
		}

		now := time.Now().UTC()
		s.mu.Lock()
		prev := s.gmailLinks[u.ID]
		refresh := tokData.RefreshToken
		if refresh == "" && prev != nil {
			refresh = prev.RefreshToken
		}
		s.gmailLinks[u.ID] = &LinkedGmail{
			UserID:       u.ID,
			Email:        email,
			AccessToken:  tokData.AccessToken,
			RefreshToken: refresh,
			ExpiresAt:    now.Add(time.Duration(tokData.ExpiresIn) * time.Second),
			ConnectedAt:  now,
		}
		s.mu.Unlock()

		http.Redirect(w, r, st.NextPath+"?gmail=connected", http.StatusFound)
	})))

	mux.Handle("POST /api/comms/gmail/disconnect", authSvc.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFromContext(r.Context())
		s.DisconnectGmail(u.ID)
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})))
}
