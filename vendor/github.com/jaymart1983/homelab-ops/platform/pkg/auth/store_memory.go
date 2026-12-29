package auth

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"
)

// MemoryStore is an in-memory Store implementation for unit tests and local dev without Postgres.
type MemoryStore struct {
	mu            sync.RWMutex
	users         map[string]*User
	sessions      map[string]*Session
	txs           map[string]*OIDCTransaction
	verifToks     map[string]*EmailVerificationToken
	webauthnCreds map[string]*WebAuthnCredential
	webauthnChals map[string]*WebAuthnChallenge
	otpChallenges map[string]*OTPChallenge
	totpFactors   map[string]*TOTPFactor
	totpRecovery  map[string][]*TOTPRecoveryCode
	Audits        []AuditEntry
}

// AuditEntry captures an audit event in MemoryStore.
type AuditEntry struct {
	EventType string
	UserID    string
	ClientID  string
	Detail    map[string]any
	At        time.Time
}

// NewMemoryStore creates an empty MemoryStore.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		users:         make(map[string]*User),
		sessions:      make(map[string]*Session),
		txs:           make(map[string]*OIDCTransaction),
		verifToks:     make(map[string]*EmailVerificationToken),
		webauthnCreds: make(map[string]*WebAuthnCredential),
		webauthnChals: make(map[string]*WebAuthnChallenge),
		otpChallenges: make(map[string]*OTPChallenge),
		totpFactors:   make(map[string]*TOTPFactor),
		totpRecovery:  make(map[string][]*TOTPRecoveryCode),
	}
}

func newUUIDLike() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

func cloneUser(u *User) *User {
	if u == nil {
		return nil
	}
	cp := *u
	if len(u.AvatarData) > 0 {
		cp.AvatarData = make([]byte, len(u.AvatarData))
		copy(cp.AvatarData, u.AvatarData)
	}
	if u.AvatarUpdatedAt != nil {
		t := *u.AvatarUpdatedAt
		cp.AvatarUpdatedAt = &t
	}
	if u.EmailVerifiedAt != nil {
		t := *u.EmailVerifiedAt
		cp.EmailVerifiedAt = &t
	}
	return &cp
}

func (m *MemoryStore) GetUserByID(_ context.Context, id string) (*User, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	u, ok := m.users[id]
	if !ok {
		return nil, ErrNotFound
	}
	return cloneUser(u), nil
}

func (m *MemoryStore) GetUserBySub(_ context.Context, sub string) (*User, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, u := range m.users {
		if u.GoogleSub != "" && u.GoogleSub == sub {
			return cloneUser(u), nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemoryStore) GetUserByEmail(_ context.Context, email string) (*User, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	target := strings.ToLower(strings.TrimSpace(email))
	for _, u := range m.users {
		if strings.ToLower(u.Email) == target {
			return cloneUser(u), nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemoryStore) CountUsers(_ context.Context) (int, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.users), nil
}

func (m *MemoryStore) CreateUserWithBootstrapRole(_ context.Context, u *User, forceAdmin bool, defaultRole string) (*User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	email := strings.ToLower(strings.TrimSpace(u.Email))
	if defaultRole == "" {
		defaultRole = "member"
	}

	// Preserve existing user & role if a concurrent login already created this email.
	for _, existing := range m.users {
		if strings.ToLower(existing.Email) == email {
			cp := cloneUser(existing)
			if u.GoogleSub != "" && cp.GoogleSub == "" {
				cp.GoogleSub = u.GoogleSub
			}
			if u.DisplayName != "" && cp.DisplayName == "" {
				cp.DisplayName = u.DisplayName
			}
			if u.AvatarURL != "" {
				cp.AvatarURL = u.AvatarURL
			}
			if forceAdmin {
				cp.Role = "admin"
			} else if strings.TrimSpace(cp.Role) == "" {
				cp.Role = defaultRole
			}
			cp.UpdatedAt = now
			m.users[cp.ID] = cp
			return cloneUser(cp), nil
		}
	}

	cp := cloneUser(u)
	cp.Email = email
	if forceAdmin || len(m.users) == 0 {
		cp.Role = "admin"
	} else {
		cp.Role = defaultRole
	}
	if cp.ID == "" {
		cp.ID = newUUIDLike()
		cp.CreatedAt = now
	}
	cp.UpdatedAt = now
	m.users[cp.ID] = cp
	return cloneUser(cp), nil
}

func (m *MemoryStore) UpsertUser(_ context.Context, u *User) (*User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	cp := cloneUser(u)
	cp.Email = strings.ToLower(strings.TrimSpace(cp.Email))
	if cp.ID == "" {
		cp.ID = newUUIDLike()
		cp.CreatedAt = now
	}
	cp.UpdatedAt = now
	m.users[cp.ID] = cp
	return cloneUser(cp), nil
}

func (m *MemoryStore) CreateSession(_ context.Context, s *Session) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *s
	if cp.ID == "" {
		cp.ID = newUUIDLike()
	}
	now := time.Now().UTC()
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = now
	}
	cp.LastSeenAt = now
	m.sessions[cp.TokenHash] = &cp
	return nil
}

func (m *MemoryStore) GetSessionByHash(_ context.Context, tokenHash string) (*Session, *User, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s, ok := m.sessions[tokenHash]
	if !ok || s.RevokedAt != nil || time.Now().After(s.ExpiresAt) {
		return nil, nil, ErrNotFound
	}
	u, ok := m.users[s.UserID]
	if !ok || !u.Active {
		return nil, nil, ErrNotFound
	}
	sc := *s
	return &sc, cloneUser(u), nil
}

func (m *MemoryStore) TouchSession(_ context.Context, sessionID string, newExpiry time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.sessions {
		if s.ID == sessionID {
			s.LastSeenAt = time.Now().UTC()
			s.ExpiresAt = newExpiry
			return nil
		}
	}
	return nil
}

func (m *MemoryStore) RevokeSession(_ context.Context, tokenHash string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.sessions[tokenHash]; ok {
		now := time.Now().UTC()
		s.RevokedAt = &now
	}
	return nil
}

func (m *MemoryStore) RevokeAllUserSessions(_ context.Context, userID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	for _, s := range m.sessions {
		if s.UserID == userID && s.RevokedAt == nil {
			s.RevokedAt = &now
		}
	}
	return nil
}

func (m *MemoryStore) PutOIDCTransaction(_ context.Context, tx *OIDCTransaction) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *tx
	m.txs[cp.StateHash] = &cp
	return nil
}

func (m *MemoryStore) ConsumeOIDCTransaction(_ context.Context, stateHash string) (*OIDCTransaction, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	tx, ok := m.txs[stateHash]
	if !ok {
		return nil, ErrNotFound
	}
	delete(m.txs, stateHash)
	if time.Now().After(tx.ExpiresAt) {
		return nil, ErrInvalidToken
	}
	cp := *tx
	return &cp, nil
}

func (m *MemoryStore) RecordAudit(_ context.Context, eventType, userID, clientID string, detail map[string]any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Audits = append(m.Audits, AuditEntry{
		EventType: eventType,
		UserID:    userID,
		ClientID:  clientID,
		Detail:    detail,
		At:        time.Now().UTC(),
	})
	return nil
}

func cloneVerifToken(tok *EmailVerificationToken) *EmailVerificationToken {
	if tok == nil {
		return nil
	}
	cp := *tok
	if tok.ConsumedAt != nil {
		t := *tok.ConsumedAt
		cp.ConsumedAt = &t
	}
	return &cp
}

func (m *MemoryStore) PutEmailVerificationToken(_ context.Context, tok *EmailVerificationToken) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.verifToks == nil {
		m.verifToks = make(map[string]*EmailVerificationToken)
	}
	now := time.Now().UTC()
	cp := cloneVerifToken(tok)
	cp.Email = strings.ToLower(strings.TrimSpace(cp.Email))
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = now
	}
	m.verifToks[cp.TokenHash] = cp
	return nil
}

func (m *MemoryStore) ConsumeEmailVerificationByToken(_ context.Context, tokenHash, purpose string, maxAttempts int) (*EmailVerificationToken, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	tok, ok := m.verifToks[tokenHash]
	if !ok || tok.Purpose != purpose {
		return nil, ErrInvalidToken
	}
	now := time.Now().UTC()
	if tok.ConsumedAt != nil || now.After(tok.ExpiresAt) {
		return nil, ErrInvalidToken
	}
	if maxAttempts > 0 && tok.Attempts >= maxAttempts {
		return nil, ErrTokenLocked
	}
	tok.ConsumedAt = &now
	return cloneVerifToken(tok), nil
}

func (m *MemoryStore) ConsumeEmailVerificationByCode(_ context.Context, email, codeHash, purpose string, maxAttempts int) (*EmailVerificationToken, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	targetEmail := strings.ToLower(strings.TrimSpace(email))
	now := time.Now().UTC()

	// Find the most recently created unconsumed, unexpired token for (email, purpose).
	var latest *EmailVerificationToken
	for _, tok := range m.verifToks {
		if tok.Purpose != purpose || strings.ToLower(tok.Email) != targetEmail {
			continue
		}
		if tok.ConsumedAt != nil || now.After(tok.ExpiresAt) {
			continue
		}
		if latest == nil || tok.CreatedAt.After(latest.CreatedAt) {
			latest = tok
		}
	}
	if latest == nil {
		return nil, ErrInvalidToken
	}
	if maxAttempts > 0 && latest.Attempts >= maxAttempts {
		return nil, ErrTokenLocked
	}
	if latest.CodeHash != codeHash {
		latest.Attempts++
		if maxAttempts > 0 && latest.Attempts >= maxAttempts {
			return nil, ErrTokenLocked
		}
		return nil, ErrInvalidToken
	}
	latest.ConsumedAt = &now
	return cloneVerifToken(latest), nil
}

func cloneWebAuthnCred(c *WebAuthnCredential) *WebAuthnCredential {
	if c == nil {
		return nil
	}
	cp := *c
	if len(c.CredentialID) > 0 {
		cp.CredentialID = append([]byte(nil), c.CredentialID...)
	}
	if len(c.PublicKey) > 0 {
		cp.PublicKey = append([]byte(nil), c.PublicKey...)
	}
	if len(c.AAGUID) > 0 {
		cp.AAGUID = append([]byte(nil), c.AAGUID...)
	}
	if c.Transports != nil {
		cp.Transports = append([]string(nil), c.Transports...)
	} else {
		cp.Transports = []string{}
	}
	if c.LastUsedAt != nil {
		t := *c.LastUsedAt
		cp.LastUsedAt = &t
	}
	return &cp
}

func cloneWebAuthnChallenge(ch *WebAuthnChallenge) *WebAuthnChallenge {
	if ch == nil {
		return nil
	}
	cp := *ch
	if len(ch.SessionData) > 0 {
		cp.SessionData = append([]byte(nil), ch.SessionData...)
	}
	if ch.ConsumedAt != nil {
		t := *ch.ConsumedAt
		cp.ConsumedAt = &t
	}
	return &cp
}

func (m *MemoryStore) PutWebAuthnChallenge(_ context.Context, ch *WebAuthnChallenge) (*WebAuthnChallenge, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.webauthnChals == nil {
		m.webauthnChals = make(map[string]*WebAuthnChallenge)
	}
	cp := cloneWebAuthnChallenge(ch)
	if cp.ID == "" {
		cp.ID = newUUIDLike()
	}
	m.webauthnChals[cp.ID] = cp
	return cloneWebAuthnChallenge(cp), nil
}

func (m *MemoryStore) ConsumeWebAuthnChallenge(_ context.Context, id, purpose string) (*WebAuthnChallenge, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ch, ok := m.webauthnChals[id]
	if !ok || ch.Purpose != purpose {
		return nil, ErrInvalidToken
	}
	now := time.Now().UTC()
	if ch.ConsumedAt != nil || now.After(ch.ExpiresAt) {
		return nil, ErrInvalidToken
	}
	ch.ConsumedAt = &now
	return cloneWebAuthnChallenge(ch), nil
}

func (m *MemoryStore) CreateWebAuthnCredential(_ context.Context, cred *WebAuthnCredential) (*WebAuthnCredential, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.webauthnCreds == nil {
		m.webauthnCreds = make(map[string]*WebAuthnCredential)
	}
	for _, existing := range m.webauthnCreds {
		if bytes.Equal(existing.CredentialID, cred.CredentialID) {
			return nil, errors.New("passkey credential already exists")
		}
	}
	cp := cloneWebAuthnCred(cred)
	if cp.ID == "" {
		cp.ID = newUUIDLike()
	}
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = time.Now().UTC()
	}
	if cp.AttestationType == "" {
		cp.AttestationType = "none"
	}
	m.webauthnCreds[cp.ID] = cp
	return cloneWebAuthnCred(cp), nil
}

func (m *MemoryStore) ListWebAuthnCredentialsByUser(_ context.Context, userID string) ([]WebAuthnCredential, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]WebAuthnCredential, 0)
	for _, c := range m.webauthnCreds {
		if c.UserID == userID {
			out = append(out, *cloneWebAuthnCred(c))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out, nil
}

func (m *MemoryStore) GetWebAuthnCredentialByCredentialID(_ context.Context, credentialID []byte) (*WebAuthnCredential, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, c := range m.webauthnCreds {
		if bytes.Equal(c.CredentialID, credentialID) {
			return cloneWebAuthnCred(c), nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemoryStore) UpdateWebAuthnCredentialUsage(_ context.Context, id string, signCount uint32, backupState bool, lastUsedAt time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.webauthnCreds[id]
	if !ok {
		return ErrNotFound
	}
	c.SignCount = signCount
	c.BackupState = backupState
	t := lastUsedAt.UTC()
	c.LastUsedAt = &t
	return nil
}

func (m *MemoryStore) DeleteWebAuthnCredential(_ context.Context, userID, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.webauthnCreds[id]
	if !ok || c.UserID != userID {
		return ErrNotFound
	}
	delete(m.webauthnCreds, id)
	return nil
}

func cloneOTPChallenge(ch *OTPChallenge) *OTPChallenge {
	if ch == nil {
		return nil
	}
	cp := *ch
	if ch.ConsumedAt != nil {
		t := *ch.ConsumedAt
		cp.ConsumedAt = &t
	}
	return &cp
}

func containsString(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

func (m *MemoryStore) PutOTPChallenge(_ context.Context, ch *OTPChallenge) (*OTPChallenge, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.otpChallenges == nil {
		m.otpChallenges = make(map[string]*OTPChallenge)
	}
	cp := cloneOTPChallenge(ch)
	if cp.ID == "" {
		cp.ID = newUUIDLike()
	}
	cp.Target = strings.ToLower(strings.TrimSpace(cp.Target))
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = time.Now().UTC()
	}
	m.otpChallenges[cp.ID] = cp
	return cloneOTPChallenge(cp), nil
}

func (m *MemoryStore) ConsumeOTPByLinkToken(_ context.Context, channels []string, linkTokenHash string, maxAttempts int) (*OTPChallenge, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if linkTokenHash == "" {
		return nil, ErrInvalidToken
	}
	now := time.Now().UTC()
	for _, ch := range m.otpChallenges {
		if ch.LinkTokenHash != linkTokenHash || !containsString(channels, ch.Channel) {
			continue
		}
		if ch.ConsumedAt != nil || now.After(ch.ExpiresAt) {
			return nil, ErrInvalidToken
		}
		if maxAttempts > 0 && ch.Attempts >= maxAttempts {
			return nil, ErrTokenLocked
		}
		ch.ConsumedAt = &now
		return cloneOTPChallenge(ch), nil
	}
	return nil, ErrInvalidToken
}

func (m *MemoryStore) ConsumeOTPByCode(_ context.Context, channels []string, target, codeHash string, maxAttempts int) (*OTPChallenge, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	normTarget := strings.ToLower(strings.TrimSpace(target))
	now := time.Now().UTC()

	var latest *OTPChallenge
	for _, ch := range m.otpChallenges {
		if !containsString(channels, ch.Channel) || strings.ToLower(strings.TrimSpace(ch.Target)) != normTarget {
			continue
		}
		if ch.ConsumedAt != nil || now.After(ch.ExpiresAt) {
			continue
		}
		if latest == nil || ch.CreatedAt.After(latest.CreatedAt) {
			latest = ch
		}
	}
	if latest == nil {
		return nil, ErrInvalidToken
	}
	if maxAttempts > 0 && latest.Attempts >= maxAttempts {
		return nil, ErrTokenLocked
	}
	if latest.CodeHash != codeHash {
		latest.Attempts++
		if maxAttempts > 0 && latest.Attempts >= maxAttempts {
			return nil, ErrTokenLocked
		}
		return nil, ErrInvalidToken
	}
	latest.ConsumedAt = &now
	return cloneOTPChallenge(latest), nil
}

func (m *MemoryStore) GetUserByPhone(_ context.Context, normalizedPhone string) (*User, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	want := normalizePhoneE164(normalizedPhone)
	if want == "" {
		return nil, ErrNotFound
	}
	for _, u := range m.users {
		if normalizePhoneE164(u.Profile.Phone) == want {
			return cloneUser(u), nil
		}
	}
	return nil, ErrNotFound
}

func cloneTOTPFactor(f *TOTPFactor) *TOTPFactor {
	if f == nil {
		return nil
	}
	cp := *f
	if f.VerifiedAt != nil {
		t := *f.VerifiedAt
		cp.VerifiedAt = &t
	}
	return &cp
}

func (m *MemoryStore) UpsertTOTPFactor(_ context.Context, factor *TOTPFactor) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.totpFactors == nil {
		m.totpFactors = make(map[string]*TOTPFactor)
	}
	cp := cloneTOTPFactor(factor)
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = time.Now().UTC()
	}
	m.totpFactors[cp.UserID] = cp
	return nil
}

func (m *MemoryStore) GetTOTPFactor(_ context.Context, userID string) (*TOTPFactor, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	f, ok := m.totpFactors[userID]
	if !ok {
		return nil, ErrNotFound
	}
	return cloneTOTPFactor(f), nil
}

func (m *MemoryStore) EnableTOTPFactor(_ context.Context, userID string, verifiedAt time.Time, lastUsedStep int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	f, ok := m.totpFactors[userID]
	if !ok {
		return ErrNotFound
	}
	t := verifiedAt.UTC()
	f.Enabled = true
	f.VerifiedAt = &t
	f.LastUsedStep = lastUsedStep
	return nil
}

func (m *MemoryStore) AdvanceTOTPLastUsedStep(_ context.Context, userID string, step int64) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f, ok := m.totpFactors[userID]
	if !ok || !f.Enabled {
		return false, ErrNotFound
	}
	if step <= f.LastUsedStep {
		return false, nil
	}
	f.LastUsedStep = step
	return true, nil
}

func (m *MemoryStore) DeleteTOTPFactor(_ context.Context, userID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.totpFactors, userID)
	delete(m.totpRecovery, userID)
	return nil
}

func (m *MemoryStore) ReplaceTOTPRecoveryCodes(_ context.Context, userID string, codeHashes []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.totpRecovery == nil {
		m.totpRecovery = make(map[string][]*TOTPRecoveryCode)
	}
	codes := make([]*TOTPRecoveryCode, 0, len(codeHashes))
	for _, h := range codeHashes {
		codes = append(codes, &TOTPRecoveryCode{
			ID:       newUUIDLike(),
			UserID:   userID,
			CodeHash: h,
		})
	}
	m.totpRecovery[userID] = codes
	return nil
}

func (m *MemoryStore) CountUnusedTOTPRecoveryCodes(_ context.Context, userID string) (int, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	n := 0
	for _, c := range m.totpRecovery[userID] {
		if c.UsedAt == nil {
			n++
		}
	}
	return n, nil
}

func (m *MemoryStore) ConsumeTOTPRecoveryCode(_ context.Context, userID, codeHash string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	for _, c := range m.totpRecovery[userID] {
		if c.UsedAt == nil && c.CodeHash == codeHash {
			c.UsedAt = &now
			return true, nil
		}
	}
	return false, nil
}
