package mcp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"
)

// MemoryStore implements Store in memory for unit tests and local dev.
type MemoryStore struct {
	mu      sync.RWMutex
	clients map[string]*OAuthClient
	codes   map[string]*AuthCode
	tokens  map[string]*OAuthToken
	pats    map[string]*PersonalAccessToken
}

// NewMemoryStore creates an empty MemoryStore.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		clients: make(map[string]*OAuthClient),
		codes:   make(map[string]*AuthCode),
		tokens:  make(map[string]*OAuthToken),
		pats:    make(map[string]*PersonalAccessToken),
	}
}

func newID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

func (m *MemoryStore) CreateClient(_ context.Context, c *OAuthClient) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *c
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = time.Now().UTC()
	}
	m.clients[cp.ClientID] = &cp
	return nil
}

func (m *MemoryStore) GetClient(_ context.Context, clientID string) (*OAuthClient, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	c, ok := m.clients[clientID]
	if !ok {
		return nil, ErrNotFound
	}
	if c.Status == "pending" && c.ExpiresAt != nil && time.Now().After(*c.ExpiresAt) {
		return nil, ErrNotFound
	}
	cp := *c
	return &cp, nil
}

func (m *MemoryStore) ActivateClient(_ context.Context, clientID, userID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.clients[clientID]
	if !ok {
		return ErrNotFound
	}
	now := time.Now().UTC()
	c.Status = "active"
	c.ApprovedByUserID = userID
	c.ApprovedAt = &now
	c.ExpiresAt = nil
	return nil
}

func (m *MemoryStore) ListActiveClients(_ context.Context) ([]*OAuthClient, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []*OAuthClient
	for _, c := range m.clients {
		if c.Status == "active" {
			cp := *c
			out = append(out, &cp)
		}
	}
	return out, nil
}

func (m *MemoryStore) RevokeClient(_ context.Context, clientID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c, ok := m.clients[clientID]; ok {
		c.Status = "revoked"
	}
	now := time.Now().UTC()
	for _, t := range m.tokens {
		if t.ClientID == clientID && t.RevokedAt == nil {
			t.RevokedAt = &now
		}
	}
	return nil
}

func (m *MemoryStore) TouchClient(_ context.Context, clientID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c, ok := m.clients[clientID]; ok {
		now := time.Now().UTC()
		c.LastUsedAt = &now
	}
	return nil
}

func (m *MemoryStore) PurgeExpiredPendingClients(_ context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	for id, c := range m.clients {
		if c.Status == "pending" && c.ExpiresAt != nil && now.After(*c.ExpiresAt) {
			delete(m.clients, id)
		}
	}
	return nil
}

func (m *MemoryStore) PutAuthCode(_ context.Context, c *AuthCode) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *c
	m.codes[cp.CodeHash] = &cp
	return nil
}

func (m *MemoryStore) ConsumeAuthCode(_ context.Context, codeHash string) (*AuthCode, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.codes[codeHash]
	if !ok || c.ConsumedAt != nil || time.Now().After(c.ExpiresAt) {
		return nil, ErrNotFound
	}
	now := time.Now().UTC()
	c.ConsumedAt = &now
	cp := *c
	return &cp, nil
}

func (m *MemoryStore) CreateOAuthToken(_ context.Context, t *OAuthToken) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *t
	if cp.ID == "" {
		cp.ID = newID()
	}
	m.tokens[cp.TokenHash] = &cp
	return nil
}

func (m *MemoryStore) GetOAuthTokenByHash(_ context.Context, tokenHash string) (*OAuthToken, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	t, ok := m.tokens[tokenHash]
	if !ok {
		return nil, ErrNotFound
	}
	cp := *t
	return &cp, nil
}

func (m *MemoryStore) MarkRefreshTokenUsed(_ context.Context, tokenID string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, t := range m.tokens {
		if t.ID == tokenID {
			if t.UsedAt != nil {
				return true, nil
			}
			now := time.Now().UTC()
			t.UsedAt = &now
			return false, nil
		}
	}
	return false, ErrNotFound
}

func (m *MemoryStore) RevokeTokenFamily(_ context.Context, familyID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	for _, t := range m.tokens {
		if t.FamilyID == familyID && t.RevokedAt == nil {
			t.RevokedAt = &now
		}
	}
	return nil
}

func (m *MemoryStore) RevokeTokenByHash(_ context.Context, tokenHash string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if t, ok := m.tokens[tokenHash]; ok && t.RevokedAt == nil {
		now := time.Now().UTC()
		t.RevokedAt = &now
	}
	return nil
}

func (m *MemoryStore) RevokeClientTokens(_ context.Context, clientID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	for _, t := range m.tokens {
		if t.ClientID == clientID && t.RevokedAt == nil {
			t.RevokedAt = &now
		}
	}
	return nil
}

func (m *MemoryStore) CreatePAT(_ context.Context, pat *PersonalAccessToken) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *pat
	if cp.ID == "" {
		cp.ID = newID()
	}
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = time.Now().UTC()
	}
	m.pats[cp.TokenHash] = &cp
	return nil
}

func (m *MemoryStore) GetPATByHash(_ context.Context, tokenHash string) (*PersonalAccessToken, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	p, ok := m.pats[tokenHash]
	if !ok || p.RevokedAt != nil {
		return nil, ErrNotFound
	}
	if p.ExpiresAt != nil && time.Now().After(*p.ExpiresAt) {
		return nil, ErrNotFound
	}
	cp := *p
	return &cp, nil
}

func (m *MemoryStore) TouchPAT(_ context.Context, patID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	for _, p := range m.pats {
		if p.ID == patID {
			p.LastUsedAt = &now
			return nil
		}
	}
	return nil
}

func (m *MemoryStore) ListPATsByUser(_ context.Context, userID string) ([]*PersonalAccessToken, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []*PersonalAccessToken
	for _, p := range m.pats {
		if p.UserID == userID && p.RevokedAt == nil {
			cp := *p
			out = append(out, &cp)
		}
	}
	return out, nil
}

func (m *MemoryStore) RevokePAT(_ context.Context, patID, userID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	for _, p := range m.pats {
		if p.ID == patID && p.UserID == userID {
			p.RevokedAt = &now
			return nil
		}
	}
	return ErrNotFound
}
