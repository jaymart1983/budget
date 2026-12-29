package auth

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/jaymart1983/homelab-ops/platform/pkg/config"
	"github.com/jaymart1983/homelab-ops/platform/pkg/security"
)

const (
	passkeyChallengeTTL    = 5 * time.Minute
	maxPasskeyLabelRunes   = 64
	maxPasskeysPerUser     = 32
	maxPasskeyBodyBytes    = 64 << 10
)

func newWebAuthnRP(cfg *config.Config) (*webauthn.WebAuthn, error) {
	if cfg == nil || cfg.PublicOriginURL == nil || cfg.PublicOrigin == "" {
		return nil, errors.New("public origin is required for webauthn")
	}
	rpID := strings.ToLower(strings.TrimSpace(cfg.PublicOriginURL.Hostname()))
	displayName := strings.TrimSpace(cfg.AppName)
	if displayName == "" {
		displayName = cfg.AppSlug
	}
	return webauthn.New(&webauthn.Config{
		RPID:                  rpID,
		RPDisplayName:         displayName,
		RPOrigins:             []string{cfg.PublicOrigin},
		AttestationPreference: protocol.PreferNoAttestation,
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			ResidentKey:        protocol.ResidentKeyRequirementRequired,
			RequireResidentKey: protocol.ResidentKeyRequired(),
			UserVerification:   protocol.VerificationPreferred,
		},
	})
}

type webAuthnUser struct {
	user  *User
	creds []WebAuthnCredential
}

func (u *webAuthnUser) WebAuthnID() []byte {
	return []byte(u.user.ID)
}

func (u *webAuthnUser) WebAuthnName() string {
	return u.user.Email
}

func (u *webAuthnUser) WebAuthnDisplayName() string {
	if strings.TrimSpace(u.user.DisplayName) != "" {
		return u.user.DisplayName
	}
	return u.user.Email
}

func (u *webAuthnUser) WebAuthnCredentials() []webauthn.Credential {
	out := make([]webauthn.Credential, 0, len(u.creds))
	for _, c := range u.creds {
		out = append(out, toWebAuthnCredential(c))
	}
	return out
}

func toWebAuthnCredential(c WebAuthnCredential) webauthn.Credential {
	transports := make([]protocol.AuthenticatorTransport, 0, len(c.Transports))
	for _, t := range c.Transports {
		if t != "" {
			transports = append(transports, protocol.AuthenticatorTransport(t))
		}
	}
	return webauthn.Credential{
		ID:              append([]byte(nil), c.CredentialID...),
		PublicKey:       append([]byte(nil), c.PublicKey...),
		AttestationType: c.AttestationType,
		Transport:       transports,
		Flags: webauthn.CredentialFlags{
			UserPresent:    true,
			BackupEligible: c.BackupEligible,
			BackupState:    c.BackupState,
		},
		Authenticator: webauthn.Authenticator{
			AAGUID:    append([]byte(nil), c.AAGUID...),
			SignCount: c.SignCount,
		},
	}
}

func fromWebAuthnCredential(userID, label string, c *webauthn.Credential) *WebAuthnCredential {
	transports := make([]string, 0, len(c.Transport))
	for _, t := range c.Transport {
		if s := string(t); s != "" {
			transports = append(transports, s)
		}
	}
	attType := strings.TrimSpace(c.AttestationType)
	if attType == "" {
		attType = "none"
	}
	return &WebAuthnCredential{
		UserID:          userID,
		CredentialID:    append([]byte(nil), c.ID...),
		PublicKey:       append([]byte(nil), c.PublicKey...),
		AttestationType: attType,
		AAGUID:          append([]byte(nil), c.Authenticator.AAGUID...),
		SignCount:       c.Authenticator.SignCount,
		Transports:      transports,
		BackupEligible:  c.Flags.BackupEligible,
		BackupState:     c.Flags.BackupState,
		Label:           label,
	}
}

func (s *Service) requirePasskeyStore(w http.ResponseWriter) (passkeyStore, bool) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.PasskeyEnabled() {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "passkey_disabled"})
		return nil, false
	}
	pkStore, ok := s.store.(passkeyStore)
	if !ok {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "passkey_store_unavailable"})
		return nil, false
	}
	return pkStore, true
}

func decodePasskeyEnvelope(r *http.Request) (challengeID string, label string, credRaw []byte, err error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxPasskeyBodyBytes+1))
	if err != nil {
		return "", "", nil, err
	}
	if len(body) > maxPasskeyBodyBytes {
		return "", "", nil, errors.New("request body too large")
	}
	body = bytes.TrimSpace(body)
	if len(body) == 0 {
		return "", "", nil, errors.New("empty request body")
	}

	var env struct {
		ChallengeID string          `json:"challenge_id"`
		Label       string          `json:"label"`
		Credential  json.RawMessage `json:"credential"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return "", "", nil, err
	}

	challengeID = strings.TrimSpace(env.ChallengeID)
	if challengeID == "" {
		challengeID = strings.TrimSpace(r.URL.Query().Get("challenge_id"))
	}
	if challengeID == "" {
		challengeID = strings.TrimSpace(r.Header.Get("X-Challenge-ID"))
	}
	label = env.Label
	if label == "" {
		label = r.URL.Query().Get("label")
	}

	if len(bytes.TrimSpace(env.Credential)) > 0 {
		credRaw = bytes.TrimSpace(env.Credential)
	} else {
		// Allow raw WebAuthn PublicKeyCredential JSON at top-level when challenge_id is passed via query/header.
		credRaw = body
	}
	return challengeID, label, credRaw, nil
}

// HandlePasskeyLoginBegin serves POST /auth/passkey/login/begin.
// Starts a zero-typing discoverable passkey login ceremony (no email required, empty allowCredentials,
// userVerification: "preferred") and returns { challenge_id, publicKey }.
func (s *Service) HandlePasskeyLoginBegin(w http.ResponseWriter, r *http.Request) {
	pkStore, ok := s.requirePasskeyStore(w)
	if !ok {
		return
	}
	clientIP := security.ClientIP(r)
	if s.startLimiter != nil && !s.startLimiter.Allow(clientIP) {
		_ = s.store.RecordAudit(r.Context(), "auth.rate_limited", "", "", map[string]any{"path": "/auth/passkey/login/begin"})
		w.Header().Set("Retry-After", "60")
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "rate_limited"})
		return
	}

	assertion, sessionData, err := s.webauthn.BeginDiscoverableLogin(
		webauthn.WithUserVerification(protocol.VerificationPreferred),
	)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "passkey_begin_failed"})
		return
	}

	expiresAt := time.Now().UTC().Add(passkeyChallengeTTL)
	if sessionData.Expires.IsZero() || sessionData.Expires.After(expiresAt) {
		sessionData.Expires = expiresAt
	}
	sdJSON, err := json.Marshal(sessionData)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "passkey_begin_failed"})
		return
	}

	saved, err := pkStore.PutWebAuthnChallenge(r.Context(), &WebAuthnChallenge{
		Challenge:   sessionData.Challenge,
		Purpose:     "login",
		SessionData: sdJSON,
		ExpiresAt:   sessionData.Expires,
	})
	if err != nil {
		if errors.Is(err, ErrPasskeyUnavailable) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "passkey_migration_required"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "passkey_challenge_store_failed"})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"challenge_id": saved.ID,
		"publicKey":    assertion.Response,
	})
}

// HandlePasskeyLoginFinish serves POST /auth/passkey/login/finish.
// Verifies a discoverable WebAuthn assertion, enforces active & allowlist status, updates sign_count
// and last_used_at, issues the standard __Host-<app>_session cookie, and audits auth.passkey.login.
func (s *Service) HandlePasskeyLoginFinish(w http.ResponseWriter, r *http.Request) {
	pkStore, ok := s.requirePasskeyStore(w)
	if !ok {
		return
	}
	clientIP := security.ClientIP(r)
	if s.startLimiter != nil && !s.startLimiter.Allow(clientIP) {
		_ = s.store.RecordAudit(r.Context(), "auth.rate_limited", "", "", map[string]any{"path": "/auth/passkey/login/finish"})
		w.Header().Set("Retry-After", "60")
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "rate_limited"})
		return
	}

	challengeID, _, credRaw, err := decodePasskeyEnvelope(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_json"})
		return
	}
	if challengeID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing_challenge_id"})
		return
	}

	parsed, err := protocol.ParseCredentialRequestResponseBytes(credRaw)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_credential"})
		return
	}

	ch, err := pkStore.ConsumeWebAuthnChallenge(r.Context(), challengeID, "login")
	if err != nil {
		if errors.Is(err, ErrPasskeyUnavailable) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "passkey_migration_required"})
			return
		}
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_challenge"})
		return
	}

	var sessionData webauthn.SessionData
	if err := json.Unmarshal(ch.SessionData, &sessionData); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "corrupt_challenge"})
		return
	}

	var (
		matchedUser *User
		matchedCred *WebAuthnCredential
		accessErr   error
	)

	_, waCred, err := s.webauthn.ValidatePasskeyLogin(func(rawID, userHandle []byte) (webauthn.User, error) {
		stored, lookupErr := pkStore.GetWebAuthnCredentialByCredentialID(r.Context(), rawID)
		if lookupErr != nil {
			return nil, lookupErr
		}
		if string(userHandle) != stored.UserID {
			return nil, errors.New("user handle mismatch")
		}
		u, uErr := s.store.GetUserByID(r.Context(), stored.UserID)
		if uErr != nil {
			return nil, uErr
		}
		if !u.Active {
			accessErr = ErrUserInactive
			return nil, ErrUserInactive
		}
		if !s.cfg.AllowPublicSignup && !s.cfg.IsAllowedEmail(u.Email) {
			accessErr = ErrEmailDenied
			return nil, ErrEmailDenied
		}
		creds, listErr := pkStore.ListWebAuthnCredentialsByUser(r.Context(), u.ID)
		if listErr != nil || len(creds) == 0 {
			creds = []WebAuthnCredential{*stored}
		}
		matchedUser = u
		matchedCred = stored
		return &webAuthnUser{user: u, creds: creds}, nil
	}, sessionData, parsed)
	if err != nil {
		if errors.Is(accessErr, ErrEmailDenied) || errors.Is(accessErr, ErrUserInactive) {
			_ = s.store.RecordAudit(r.Context(), "auth.passkey.denied", "", "", map[string]any{"reason": accessErr.Error()})
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "access_denied"})
			return
		}
		_ = s.store.RecordAudit(r.Context(), "auth.passkey.failed", "", "", map[string]any{"reason": "verification_failed"})
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "passkey_verification_failed"})
		return
	}

	if waCred.Authenticator.CloneWarning {
		_ = s.store.RecordAudit(r.Context(), "auth.passkey.clone_detected", matchedUser.ID, "", map[string]any{
			"credential_id": matchedCred.ID,
			"label":         matchedCred.Label,
		})
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "passkey_clone_detected"})
		return
	}

	now := time.Now().UTC()
	if err := pkStore.UpdateWebAuthnCredentialUsage(r.Context(), matchedCred.ID, waCred.Authenticator.SignCount, waCred.Flags.BackupState, now); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "passkey_update_failed"})
		return
	}

	if err := s.issueSessionCookie(w, r, matchedUser); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "session_failed"})
		return
	}

	_ = s.store.RecordAudit(r.Context(), "auth.passkey.login", matchedUser.ID, "", map[string]any{
		"credential_id": matchedCred.ID,
		"label":         matchedCred.Label,
		"sign_count":    waCred.Authenticator.SignCount,
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"user": filterUserProfile(matchedUser, s.cfg.ProfileFields),
	})
}

// HandlePasskeyRegisterBegin serves POST /api/me/passkeys/begin (authenticated).
// Begins a discoverable passkey registration ceremony with residentKey="required",
// requireResidentKey=true, and userVerification="preferred".
func (s *Service) HandlePasskeyRegisterBegin(w http.ResponseWriter, r *http.Request) {
	pkStore, ok := s.requirePasskeyStore(w)
	if !ok {
		return
	}
	u, _ := UserFromContext(r.Context())

	existing, err := pkStore.ListWebAuthnCredentialsByUser(r.Context(), u.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "passkey_list_failed"})
		return
	}
	if len(existing) >= maxPasskeysPerUser {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "passkey_limit_reached", "max": maxPasskeysPerUser})
		return
	}

	waUser := &webAuthnUser{user: u, creds: existing}
	exclusions := make([]protocol.CredentialDescriptor, 0, len(existing))
	for _, c := range existing {
		wc := toWebAuthnCredential(c)
		exclusions = append(exclusions, wc.Descriptor())
	}

	creation, sessionData, err := s.webauthn.BeginRegistration(
		waUser,
		webauthn.WithAuthenticatorSelection(protocol.AuthenticatorSelection{
			ResidentKey:        protocol.ResidentKeyRequirementRequired,
			RequireResidentKey: protocol.ResidentKeyRequired(),
			UserVerification:   protocol.VerificationPreferred,
		}),
		webauthn.WithExclusions(exclusions),
		webauthn.WithConveyancePreference(protocol.PreferNoAttestation),
	)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "passkey_begin_failed"})
		return
	}

	expiresAt := time.Now().UTC().Add(passkeyChallengeTTL)
	if sessionData.Expires.IsZero() || sessionData.Expires.After(expiresAt) {
		sessionData.Expires = expiresAt
	}
	sdJSON, err := json.Marshal(sessionData)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "passkey_begin_failed"})
		return
	}

	saved, err := pkStore.PutWebAuthnChallenge(r.Context(), &WebAuthnChallenge{
		Challenge:   sessionData.Challenge,
		Purpose:     "register",
		UserID:      u.ID,
		SessionData: sdJSON,
		ExpiresAt:   sessionData.Expires,
	})
	if err != nil {
		if errors.Is(err, ErrPasskeyUnavailable) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "passkey_migration_required"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "passkey_challenge_store_failed"})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"challenge_id": saved.ID,
		"publicKey":    creation.Response,
	})
}

// HandlePasskeyRegisterFinish serves POST /api/me/passkeys/finish (authenticated).
// Verifies the WebAuthn attestation response, persists the passkey with a sanitized label,
// returns passkey metadata, and audits auth.passkey.registered.
func (s *Service) HandlePasskeyRegisterFinish(w http.ResponseWriter, r *http.Request) {
	pkStore, ok := s.requirePasskeyStore(w)
	if !ok {
		return
	}
	u, _ := UserFromContext(r.Context())

	challengeID, rawLabel, credRaw, err := decodePasskeyEnvelope(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_json"})
		return
	}
	if challengeID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing_challenge_id"})
		return
	}

	label := sanitizeSingleLine(rawLabel)
	if utf8.RuneCountInString(label) > maxPasskeyLabelRunes {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "field_too_long", "field": "label", "max": maxPasskeyLabelRunes})
		return
	}
	if label == "" {
		label = "Passkey"
	}

	parsed, err := protocol.ParseCredentialCreationResponseBytes(credRaw)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_credential"})
		return
	}

	ch, err := pkStore.ConsumeWebAuthnChallenge(r.Context(), challengeID, "register")
	if err != nil {
		if errors.Is(err, ErrPasskeyUnavailable) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "passkey_migration_required"})
			return
		}
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_challenge"})
		return
	}
	if ch.UserID != u.ID {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_challenge"})
		return
	}

	var sessionData webauthn.SessionData
	if err := json.Unmarshal(ch.SessionData, &sessionData); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "corrupt_challenge"})
		return
	}

	existing, err := pkStore.ListWebAuthnCredentialsByUser(r.Context(), u.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "passkey_list_failed"})
		return
	}
	waUser := &webAuthnUser{user: u, creds: existing}

	waCred, err := s.webauthn.CreateCredential(waUser, sessionData, parsed)
	if err != nil {
		_ = s.store.RecordAudit(r.Context(), "auth.passkey.register_failed", u.ID, "", map[string]any{"reason": "attestation_failed"})
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "passkey_registration_failed"})
		return
	}

	saved, err := pkStore.CreateWebAuthnCredential(r.Context(), fromWebAuthnCredential(u.ID, label, waCred))
	if err != nil {
		if errors.Is(err, ErrPasskeyUnavailable) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "passkey_migration_required"})
			return
		}
		writeJSON(w, http.StatusConflict, map[string]any{"error": "passkey_already_registered"})
		return
	}

	_ = s.store.RecordAudit(r.Context(), "auth.passkey.registered", u.ID, "", map[string]any{
		"credential_id":   saved.ID,
		"label":           saved.Label,
		"backup_eligible": saved.BackupEligible,
		"backup_state":    saved.BackupState,
	})

	writeJSON(w, http.StatusCreated, map[string]any{"passkey": saved})
}

// HandleListPasskeys serves GET /api/me/passkeys (authenticated).
func (s *Service) HandleListPasskeys(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	u, _ := UserFromContext(r.Context())
	pkStore, ok := s.store.(passkeyStore)
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{"passkeys": []WebAuthnCredential{}})
		return
	}
	list, err := pkStore.ListWebAuthnCredentialsByUser(r.Context(), u.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "passkey_list_failed"})
		return
	}
	if list == nil {
		list = []WebAuthnCredential{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"passkeys": list})
}

// HandleDeletePasskey serves DELETE /api/me/passkeys/{id} (authenticated).
func (s *Service) HandleDeletePasskey(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	u, _ := UserFromContext(r.Context())
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing_passkey_id"})
		return
	}
	pkStore, ok := s.store.(passkeyStore)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not_found"})
		return
	}
	if err := pkStore.DeleteWebAuthnCredential(r.Context(), u.ID, id); err != nil {
		if errors.Is(err, ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "not_found"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "passkey_delete_failed"})
		return
	}
	_ = s.store.RecordAudit(r.Context(), "auth.passkey.deleted", u.ID, "", map[string]any{"credential_id": id})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
