package auth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"strings"
	"sync"
	"time"
)

// MemoryStore is an in-memory Store implementation for unit tests and local dev without Postgres.
type MemoryStore struct {
	mu       sync.RWMutex
	users      map[string]*User
	sessions   map[string]*Session
	txs        map[string]*OIDCTransaction
	verifToks  map[string]*EmailVerificationToken
	Audits     []AuditEntry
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
		users:     make(map[string]*User),
		sessions:  make(map[string]*Session),
		txs:       make(map[string]*OIDCTransaction),
		verifToks: make(map[string]*EmailVerificationToken),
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
