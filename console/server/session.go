package main

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/argon2"
)

const (
	passwordMax     = 1024
	passwordMin     = 12
	hashMemory      = 64 * 1024
	hashTime        = 3
	hashParallelism = 1
	hashPrefix      = "$argon2id$v=19$m=65536,t=3,p=1$"
	idleExpiry      = 30 * time.Minute
	absoluteExpiry  = 8 * time.Hour
	loginWindow     = 10 * time.Minute
)

type passwordHash struct{ salt, key []byte }

func makePasswordHash(password string) (string, error) {
	if len(password) < passwordMin || len(password) > passwordMax {
		return "", errors.New("password must be 12–1024 bytes")
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(password), salt, hashTime, hashMemory, hashParallelism, 32)
	return hashPrefix + base64.RawStdEncoding.EncodeToString(salt) + "$" + base64.RawStdEncoding.EncodeToString(key), nil
}

func parsePasswordHash(input string) (passwordHash, error) {
	var h passwordHash
	if !strings.HasPrefix(input, hashPrefix) {
		return h, errors.New("unsupported hash parameters")
	}
	parts := strings.Split(strings.TrimPrefix(input, hashPrefix), "$")
	if len(parts) != 2 {
		return h, errors.New("invalid hash format")
	}
	var err error
	h.salt, err = base64.RawStdEncoding.Strict().DecodeString(parts[0])
	if err != nil || len(h.salt) != 16 {
		return passwordHash{}, errors.New("invalid salt")
	}
	h.key, err = base64.RawStdEncoding.Strict().DecodeString(parts[1])
	if err != nil || len(h.key) != 32 {
		return passwordHash{}, errors.New("invalid hash")
	}
	return h, nil
}

func (h passwordHash) verify(password string) bool {
	if len(password) < passwordMin || len(password) > passwordMax {
		return false
	}
	key := argon2.IDKey([]byte(password), h.salt, hashTime, hashMemory, hashParallelism, 32)
	return subtle.ConstantTimeCompare(key, h.key) == 1
}

func randomToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

type session struct {
	csrf              string
	created, lastUsed time.Time
}

func (s session) expires() time.Time {
	return minTime(s.lastUsed.Add(idleExpiry), s.created.Add(absoluteExpiry))
}
func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

type sessionStore struct {
	mu      sync.Mutex
	entries map[[32]byte]session
	now     func() time.Time
}

func newSessions() *sessionStore {
	return &sessionStore{entries: make(map[[32]byte]session), now: time.Now}
}

func (s *sessionStore) create(previous string) (string, session, error) {
	token, err := randomToken()
	if err != nil {
		return "", session{}, err
	}
	csrf, err := randomToken()
	if err != nil {
		return "", session{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	delete(s.entries, sha256.Sum256([]byte(previous)))
	for k, v := range s.entries {
		if !now.Before(v.expires()) {
			delete(s.entries, k)
		}
	}
	if len(s.entries) >= 5 {
		// Keep the store bounded; a successful reauthentication can evict oldest.
		var oldest [32]byte
		first := true
		for k, v := range s.entries {
			if first || v.created.Before(s.entries[oldest].created) {
				oldest, first = k, false
			}
		}
		delete(s.entries, oldest)
	}
	entry := session{csrf: csrf, created: now, lastUsed: now}
	s.entries[sha256.Sum256([]byte(token))] = entry
	return token, entry, nil
}

func (s *sessionStore) get(token string) (session, bool) {
	return s.lookup(token, true)
}
func (s *sessionStore) lookup(token string, touch bool) (session, bool) {
	if len(token) != 43 {
		return session{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	k := sha256.Sum256([]byte(token))
	entry, ok := s.entries[k]
	now := s.now()
	if !ok || !now.Before(entry.expires()) {
		delete(s.entries, k)
		return session{}, false
	}
	if touch {
		entry.lastUsed = now
		s.entries[k] = entry
	}
	return entry, true
}

func (s *sessionStore) revoke(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.entries, sha256.Sum256([]byte(token)))
}

// Development intentionally has one trusted loopback source. Throttle all
// attempts, not just failures, and permit only one memory-hard verification.
type loginLimiter struct {
	mu       sync.Mutex
	attempts []time.Time
	inFlight bool
	now      func() time.Time
}

func (l *loginLimiter) begin() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	kept := l.attempts[:0]
	for _, t := range l.attempts {
		if now.Sub(t) < loginWindow {
			kept = append(kept, t)
		}
	}
	l.attempts = kept
	if l.inFlight || len(l.attempts) >= 5 {
		return false
	}
	l.attempts = append(l.attempts, now)
	l.inFlight = true
	return true
}
func (l *loginLimiter) end() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.inFlight = false
}
