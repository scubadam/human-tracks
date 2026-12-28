package store

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	maxAPIKeys        = 50
	maxAPIKeyNameLen  = 80
	apiKeyPrefixTag   = "htk_"
	lastUsedTouchStep = 60 * time.Second
)

var ErrNotFound = errors.New("not found")

// Session represents an authenticated browser session stored in SQLite (keyed by token SHA-256 hash).
type Session struct {
	Subject   string    `json:"subject"`
	Username  string    `json:"username"`
	Email     string    `json:"email"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

// APIKey represents a revocable bearer API key without exposing its hash or raw secret.
type APIKey struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Prefix    string     `json:"prefix"`
	CreatedBy string     `json:"created_by"`
	CreatedAt time.Time  `json:"created_at"`
	LastUsed  *time.Time `json:"last_used,omitempty"`
}

func hashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func randomBytes(n int) ([]byte, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	return b, nil
}

// CreateSession generates a 256-bit opaque session token, stores only its SHA-256 hash,
// prunes expired sessions, and returns the raw token for the HttpOnly cookie.
func (s *Store) CreateSession(subject, username, email string, ttl time.Duration) (string, error) {
	if ttl <= 0 {
		ttl = 168 * time.Hour
	}
	b, err := randomBytes(32)
	if err != nil {
		return "", fmt.Errorf("generate session token: %w", err)
	}
	raw := base64.RawURLEncoding.EncodeToString(b)
	now := time.Now().UTC()
	expires := now.Add(ttl)

	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	if _, err := tx.Exec(`DELETE FROM sessions WHERE expires_at_unix_nano <= ?`, now.UnixNano()); err != nil {
		_ = tx.Rollback()
		return "", err
	}
	if _, err := tx.Exec(`
INSERT INTO sessions (token_hash, subject, username, email, created_at_unix_nano, expires_at_unix_nano)
VALUES (?, ?, ?, ?, ?, ?)`,
		hashToken(raw), strings.TrimSpace(subject), strings.TrimSpace(username), strings.TrimSpace(email),
		now.UnixNano(), expires.UnixNano()); err != nil {
		_ = tx.Rollback()
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return raw, nil
}

// GetSession looks up a non-expired session by raw token.
func (s *Store) GetSession(rawToken string) (Session, bool) {
	rawToken = strings.TrimSpace(rawToken)
	if rawToken == "" {
		return Session{}, false
	}
	var sess Session
	var createdNano, expiresNano int64
	err := s.db.QueryRow(`
SELECT subject, username, email, created_at_unix_nano, expires_at_unix_nano
FROM sessions
WHERE token_hash = ? AND expires_at_unix_nano > ?`,
		hashToken(rawToken), time.Now().UTC().UnixNano()).
		Scan(&sess.Subject, &sess.Username, &sess.Email, &createdNano, &expiresNano)
	if err != nil {
		return Session{}, false
	}
	sess.CreatedAt = time.Unix(0, createdNano).UTC()
	sess.ExpiresAt = time.Unix(0, expiresNano).UTC()
	return sess, true
}

// DeleteSession revokes a browser session by raw token.
func (s *Store) DeleteSession(rawToken string) error {
	rawToken = strings.TrimSpace(rawToken)
	if rawToken == "" {
		return nil
	}
	_, err := s.db.Exec(`DELETE FROM sessions WHERE token_hash = ?`, hashToken(rawToken))
	return err
}

// CreateAPIKey generates a new revocable API key (`htk_...`), stores only its SHA-256 hash,
// and returns both metadata and the one-time raw token.
func (s *Store) CreateAPIKey(name, createdBy string) (APIKey, string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return APIKey{}, "", fmt.Errorf("key name must not be empty")
	}
	if len(name) > maxAPIKeyNameLen {
		return APIKey{}, "", fmt.Errorf("key name exceeds max length (%d chars)", maxAPIKeyNameLen)
	}
	createdBy = strings.TrimSpace(createdBy)
	if createdBy == "" {
		createdBy = "local"
	}

	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM api_keys`).Scan(&count); err != nil {
		return APIKey{}, "", err
	}
	if count >= maxAPIKeys {
		return APIKey{}, "", fmt.Errorf("maximum number of API keys (%d) reached", maxAPIKeys)
	}

	idBytes, err := randomBytes(8)
	if err != nil {
		return APIKey{}, "", fmt.Errorf("generate api key id: %w", err)
	}
	secretBytes, err := randomBytes(32)
	if err != nil {
		return APIKey{}, "", fmt.Errorf("generate api key secret: %w", err)
	}

	id := hex.EncodeToString(idBytes)
	rawKey := apiKeyPrefixTag + base64.RawURLEncoding.EncodeToString(secretBytes)
	prefix := rawKey[:12] + "..."
	now := time.Now().UTC()

	if _, err := s.db.Exec(`
INSERT INTO api_keys (id, name, prefix, key_hash, created_by, created_at_unix_nano, last_used_unix_nano)
VALUES (?, ?, ?, ?, ?, ?, 0)`,
		id, name, prefix, hashToken(rawKey), createdBy, now.UnixNano()); err != nil {
		return APIKey{}, "", err
	}

	return APIKey{
		ID:        id,
		Name:      name,
		Prefix:    prefix,
		CreatedBy: createdBy,
		CreatedAt: now,
	}, rawKey, nil
}

// ValidateAPIKey checks a raw bearer API key by SHA-256 hash and throttles last_used updates.
func (s *Store) ValidateAPIKey(rawKey string) (APIKey, bool) {
	rawKey = strings.TrimSpace(rawKey)
	if rawKey == "" {
		return APIKey{}, false
	}
	var key APIKey
	var createdNano, lastUsedNano int64
	err := s.db.QueryRow(`
SELECT id, name, prefix, created_by, created_at_unix_nano, last_used_unix_nano
FROM api_keys
WHERE key_hash = ?`, hashToken(rawKey)).
		Scan(&key.ID, &key.Name, &key.Prefix, &key.CreatedBy, &createdNano, &lastUsedNano)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			return APIKey{}, false
		}
		return APIKey{}, false
	}
	key.CreatedAt = time.Unix(0, createdNano).UTC()
	now := time.Now().UTC()
	if lastUsedNano == 0 || now.Sub(time.Unix(0, lastUsedNano)) > lastUsedTouchStep {
		_, _ = s.db.Exec(`UPDATE api_keys SET last_used_unix_nano = ? WHERE id = ?`, now.UnixNano(), key.ID)
		key.LastUsed = &now
	} else {
		lu := time.Unix(0, lastUsedNano).UTC()
		key.LastUsed = &lu
	}
	return key, true
}

// ListAPIKeys returns all active API keys newest-first without sensitive hashes.
func (s *Store) ListAPIKeys() ([]APIKey, error) {
	rows, err := s.db.Query(`
SELECT id, name, prefix, created_by, created_at_unix_nano, last_used_unix_nano
FROM api_keys
ORDER BY created_at_unix_nano DESC, rowid DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []APIKey{}
	for rows.Next() {
		var k APIKey
		var createdNano, lastUsedNano int64
		if err := rows.Scan(&k.ID, &k.Name, &k.Prefix, &k.CreatedBy, &createdNano, &lastUsedNano); err != nil {
			return nil, err
		}
		k.CreatedAt = time.Unix(0, createdNano).UTC()
		if lastUsedNano > 0 {
			lu := time.Unix(0, lastUsedNano).UTC()
			k.LastUsed = &lu
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// RevokeAPIKey deletes an API key by ID.
func (s *Store) RevokeAPIKey(id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return ErrNotFound
	}
	res, err := s.db.Exec(`DELETE FROM api_keys WHERE id = ?`, id)
	if err != nil {
		return err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

// HasAPIKeys reports whether at least one generated API key exists.
func (s *Store) HasAPIKeys() bool {
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM api_keys`).Scan(&count); err != nil {
		return false
	}
	return count > 0
}
