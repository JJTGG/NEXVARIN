package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const testPassword = "fixture-only-password"

func testHash(t *testing.T) passwordHash {
	t.Helper()
	encoded, err := makePasswordHash(testPassword)
	if err != nil {
		t.Fatal(err)
	}
	hash, err := parsePasswordHash(encoded)
	if err != nil {
		t.Fatal(err)
	}
	return hash
}

func TestPasswordHash(t *testing.T) {
	h := testHash(t)
	if !h.verify(testPassword) || h.verify("incorrect-password") {
		t.Fatal("verification mismatch")
	}
	if _, err := makePasswordHash("short"); err == nil {
		t.Fatal("short accepted")
	}
	if _, err := parsePasswordHash("$argon2id$v=19$m=1,t=3,p=1$foo$bar"); err == nil {
		t.Fatal("unsupported hash accepted")
	}
}

func TestSessionsExpiryAndRotation(t *testing.T) {
	store := newSessions()
	now := time.Unix(10000, 0)
	store.now = func() time.Time { return now }
	first, one, err := store.create("")
	if err != nil {
		t.Fatal(err)
	}
	second, two, err := store.create(first)
	if err != nil {
		t.Fatal(err)
	}
	if first == second || one.csrf == two.csrf {
		t.Fatal("token reused")
	}
	if _, ok := store.get(first); ok {
		t.Fatal("old session not revoked")
	}
	now = now.Add(29 * time.Minute)
	if _, ok := store.get(second); !ok {
		t.Fatal("premature idle expiry")
	}
	now = now.Add(30 * time.Minute)
	if _, ok := store.get(second); ok {
		t.Fatal("idle session retained")
	}
	token, _, _ := store.create("")
	for range 16 {
		now = now.Add(29 * time.Minute)
		if _, ok := store.get(token); !ok {
			t.Fatal("expired before absolute limit")
		}
	}
	now = now.Add(16 * time.Minute)
	if _, ok := store.get(token); ok {
		t.Fatal("absolute expiry not enforced")
	}
}

func TestSessionCapAndRevocation(t *testing.T) {
	store := newSessions()
	now := time.Unix(10000, 0)
	store.now = func() time.Time { return now }
	tokens := []string{}
	for range 6 {
		token, _, err := store.create("")
		if err != nil {
			t.Fatal(err)
		}
		tokens = append(tokens, token)
		now = now.Add(time.Second)
	}
	if len(store.entries) != 5 {
		t.Fatal("session cap")
	}
	if _, ok := store.get(tokens[0]); ok {
		t.Fatal("oldest not evicted")
	}
	store.revoke(tokens[5])
	if _, ok := store.get(tokens[5]); ok {
		t.Fatal("revoked still valid")
	}
}

func TestLoginLimiter(t *testing.T) {
	now := time.Unix(10000, 0)
	l := loginLimiter{now: func() time.Time { return now }}
	for range 5 {
		if !l.begin() {
			t.Fatal("early throttle")
		}
		if l.begin() {
			t.Fatal("concurrent verification")
		}
		l.end()
	}
	if l.begin() {
		t.Fatal("too many attempts accepted")
	}
	now = now.Add(loginWindow)
	if !l.begin() {
		t.Fatal("limiter did not recover")
	}
}

func TestPrivateFileAndConfig(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "secret")
	if err := os.WriteFile(p, []byte("local-secret-fixture-0123456789abcdef\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if s, err := readPrivateFile(p, 128); err != nil || s != "local-secret-fixture-0123456789abcdef" {
		t.Fatal("private file read")
	}
	if err := os.Chmod(p, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := readPrivateFile(p, 128); err == nil {
		t.Fatal("world-readable secret accepted")
	}
	t.Setenv("NEXVARIN_CONSOLE_DEV", "")
	if _, err := loadConfig(); err == nil {
		t.Fatal("production mode started")
	}
	for _, addr := range []string{"0.0.0.0:4173", "localhost:4173", "127.0.0.1:0", "127.0.0.1:65536", "127.0.0.1:04173", "[::1]:4173"} {
		if loopbackAddress(addr) {
			t.Fatalf("allowed %s", addr)
		}
	}
	if !loopbackAddress("127.0.0.1:4173") {
		t.Fatal("rejected loopback")
	}
	t.Setenv("NEXVARIN_CONSOLE_DEV", "1")
	t.Setenv("NEXVARIN_CONSOLE_LISTEN_ADDR", "0.0.0.0:4173")
	if _, err := loadConfig(); err == nil {
		t.Fatal("nonloopback server allowed")
	}
	t.Setenv("NEXVARIN_CONSOLE_LISTEN_ADDR", "127.0.0.1:4173")
	t.Setenv("NEXVARIN_CONSOLE_ENGINE_ADDR", "127.0.0.1:4173")
	if _, err := loadConfig(); err == nil {
		t.Fatal("loop to own server allowed")
	}
	t.Setenv("NEXVARIN_CONSOLE_ENGINE_ADDR", "127.0.0.1:8080")
	t.Setenv("NEXVARIN_CONSOLE_PROJECT_ID", "10000000-0000-4000-8000-000000000001")
	t.Setenv("NEXVARIN_CONSOLE_REPOSITORY_ID", "20000000-0000-4000-8000-000000000001")
	t.Setenv("NEXVARIN_CONSOLE_ENGINE_TOKEN_FILE", p)
	hash, _ := makePasswordHash(testPassword)
	hp := filepath.Join(dir, "hash")
	if err := os.WriteFile(hp, []byte(fmt.Sprintln(hash)), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NEXVARIN_CONSOLE_PASSWORD_HASH_FILE", hp)
	if _, err := loadConfig(); err == nil {
		t.Fatal("open token file accepted")
	}
	if err := os.Chmod(p, 0600); err != nil {
		t.Fatal(err)
	}
	if cfg, err := loadConfig(); err != nil || cfg.engineToken != "local-secret-fixture-0123456789abcdef" {
		t.Fatalf("valid config rejected: %v", err)
	}
	t.Setenv("NEXVARIN_CONSOLE_CONNECTOR_SOCKET", filepath.Join(dir, "control.sock"))
	if _, err := loadConfig(); err == nil {
		t.Fatal("mixed direct and connector config accepted")
	}
	t.Setenv("NEXVARIN_CONSOLE_ENGINE_ADDR", "")
	t.Setenv("NEXVARIN_CONSOLE_ENGINE_TOKEN_FILE", "")
	if cfg, err := loadConfig(); err != nil || cfg.engineToken != "" || cfg.engineOrigin != connectorOrigin {
		t.Fatalf("connector config rejected: %v", err)
	}

}
