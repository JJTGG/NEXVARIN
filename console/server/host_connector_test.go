package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestHostConnectorProtocolBoundary(t *testing.T) { testHostConnectorBoundary(t, false) }
func TestHostConnectorSocketBoundary(t *testing.T) {
	if os.Getenv("NEXVARIN_TEST_SKIP_UNIX_SOCKET") == "1" {
		t.Skip("explicit local executor limitation; Linux CI must exercise AF_UNIX")
	}
	testHostConnectorBoundary(t, true)
}
func testHostConnectorBoundary(t *testing.T, unix bool) {
	var calls atomic.Int32
	var writes atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("X-Forwarded-Host") != "" || r.Header.Get("Cookie") != "" {
			t.Error("client header leaked")
		}
		switch r.URL.Path {
		case "/health/live":
			writeJSON(w, 200, map[string]string{"status": "ok"})
		case "/v1/operations/" + anotherID:
			foreign := testScope
			foreign.RepositoryID = anotherID
			writeJSON(w, 200, opFixture(foreign, anotherID, "succeeded", "build"))
		case "/v1/operations/" + operationID:
			writeJSON(w, 200, opFixture(testScope, operationID, "succeeded", "build"))
		default:
			if r.Header.Get("Authorization") != "Bearer "+testToken {
				t.Error("host credential absent")
			}
			if r.Method == "POST" {
				if r.Header.Get("Idempotency-Key") != "connector-key-0123456789abcdef" {
					t.Error("key not preserved")
				}
				n := writes.Add(1)
				if n == 1 {
					w.Header().Set("Idempotency-Replayed", "false")
					writeJSON(w, 202, opFixture(testScope, operationID, "queued", "build"))
				} else {
					w.Header().Set("Idempotency-Replayed", "true")
					writeJSON(w, 200, opFixture(testScope, operationID, "queued", "build"))
				}
			} else {
				writeJSON(w, 200, map[string]any{"items": []any{opFixture(testScope, operationID, "succeeded", "build")}, "nextCursor": nil})
			}
		}
	}))
	defer upstream.Close()
	dir, err := os.MkdirTemp("", "nxv-socket-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "control.sock")
	var l net.Listener
	if unix {
		l, err = listenConnector(socket)
		if err != nil {
			t.Fatal(err)
		}
		if info, err := os.Stat(socket); err != nil || info.Mode().Perm() != 0600 || info.Mode()&os.ModeSocket == 0 {
			t.Fatal("socket is not private")
		}
		if other, err := listenConnector(socket); err == nil {
			other.Close()
			t.Fatal("existing socket replaced")
		}
	} else {
		// Test-only transport to exercise the same handler where AF_UNIX is blocked.
		l, err = net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
	}
	defer l.Close()
	lifetime, cancel := context.WithCancel(context.Background())
	defer cancel()
	e := newEngine(config{engineOrigin: upstream.URL, engineToken: testToken, scope: testScope})
	server := &http.Server{Handler: connectorHandler(e, lifetime)}
	done := make(chan struct{})
	go func() { _ = server.Serve(l); close(done) }()
	defer func() { server.Close(); <-done }()
	client := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, l.Addr().Network(), l.Addr().String())
	}}}
	defer client.CloseIdleConnections()
	send := func(method, p, body, key, host string, headers map[string]string) (int, string, http.Header) {
		t.Helper()
		r, err := http.NewRequest(method, connectorOrigin+p, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if host != "" {
			r.Host = host
		}
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		if key != "" {
			r.Header.Set("Idempotency-Key", key)
		}
		for name, value := range headers {
			r.Header.Set(name, value)
		}
		resp, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(b), resp.Header
	}
	prefix := e.repositoryPath()
	before := calls.Load()
	for _, tt := range []struct {
		method, path, body, key, host string
		headers                       map[string]string
	}{
		{"GET", "/v1/other", "", "", "", nil},
		{"GET", strings.Replace(prefix, testScope.RepositoryID, anotherID, 1) + "/operations", "", "", "", nil},
		{"GET", prefix + "/operations?limit=20&limit=20", "", "", "", nil},
		{"GET", "/v1/operations/%33" + operationID[1:], "", "", "", nil},
		{"GET", "/health/live?x=1", "", "", "", nil},
		{"GET", "/health/live", "", "", "evil.invalid", nil},
		{"GET", "/health/live", "", "", "", map[string]string{"Authorization": "Bearer attacker"}},
		{"POST", prefix + "/operations", `{"operationType":"cleanup"}`, "connector-key-0123456789abcdef", "", nil},
		{"POST", prefix + "/operations", `{"operationType":"build","operationType":"build","sourceRevision":"` + testRevision + `"}`, "connector-key-0123456789abcdef", "", nil},
		{"POST", prefix + "/deployments", "", "", "", nil},
		{"DELETE", prefix + "/operations", "", "", "", nil},
	} {
		code, _, _ := send(tt.method, tt.path, tt.body, tt.key, tt.host, tt.headers)
		if code < 400 || code >= 500 {
			t.Fatalf("invalid request accepted: %s %s (%d)", tt.method, tt.path, code)
		}
	}
	if calls.Load() != before {
		t.Fatal("denied requests reached Engine")
	}
	code, b, _ := send("GET", "/v1/operations/"+anotherID, "", "", "", nil)
	if code != 404 || strings.Contains(b, anotherID) {
		t.Fatal("foreign operation disclosed")
	}
	code, b, _ = send("GET", "/v1/operations/"+operationID, "", "", "", map[string]string{"X-Forwarded-Host": "attacker"})
	if code != 200 || strings.Contains(b, testToken) || strings.Contains(b, "private-field") {
		t.Fatal("read not redacted")
	}
	body := `{"operationType":"build","sourceRevision":"` + testRevision + `"}`
	for i, want := range []int{202, 200} {
		code, b, h := send("POST", prefix+"/operations", body, "connector-key-0123456789abcdef", "", nil)
		if code != want || h.Get("Idempotency-Replayed") != []string{"false", "true"}[i] || strings.Contains(b, testToken) {
			t.Fatalf("unexpected submit %d %s", code, b)
		}
	}
	if unix {
		cfg := config{listen: "127.0.0.1:4173", origin: "http://127.0.0.1:4173", connectorSocket: socket, scope: testScope, password: testHash(t)}
		a := newApp(cfg)
		if a.engine.token != "" {
			t.Fatal("BFF retains Engine token")
		}
		c, _ := loginFixture(t, a)
		w := req(a, "GET", apiRepoPath()+"/operations", "", c, "", "")
		if w.Code != 200 || strings.Contains(w.Body.String(), testToken) {
			t.Fatalf("BFF socket request failed: %d %s", w.Code, w.Body)
		}
	}
	cancel()
	before = calls.Load()
	code, _, _ = send("GET", "/health/live", "", "", "", nil)
	if code != 503 || calls.Load() != before {
		t.Fatal("revoked lifetime allowed new upstream call")
	}
}

func TestHostConnectorSocketPath(t *testing.T) {
	dir, err := os.MkdirTemp("", "nxv-path-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "control.sock")
	if err = os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if l, err := listenConnector(socket); err == nil {
		l.Close()
		t.Fatal("public parent accepted")
	}
	if err = os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(socket, []byte("sentinel"), 0600); err != nil {
		t.Fatal(err)
	}
	if l, err := listenConnector(socket); err == nil {
		l.Close()
		t.Fatal("regular file replaced")
	}
	b, err := os.ReadFile(socket)
	if err != nil || string(b) != "sentinel" {
		t.Fatal("existing path mutated")
	}
	if validSocketPath("relative.sock") || validSocketPath("/tmp/../tmp/a.sock") {
		t.Fatal("unsafe path accepted")
	}
}

func TestHostConnectorLifetimeCancelsInFlight(t *testing.T) {
	entered := make(chan struct{})
	canceled := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { close(entered); <-r.Context().Done(); close(canceled) }))
	defer upstream.Close()
	lifetime, cancel := context.WithCancel(context.Background())
	defer cancel()
	e := newEngine(config{engineOrigin: upstream.URL, engineToken: testToken, scope: testScope})
	h := connectorHandler(e, lifetime)
	done := make(chan struct{})
	go func() {
		defer close(done)
		r := httptest.NewRequest("GET", "/health/live", nil)
		r.Host = connectorHost
		h.ServeHTTP(httptest.NewRecorder(), r)
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("upstream not entered")
	}
	cancel()
	select {
	case <-canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("upstream context not canceled")
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("handler not canceled")
	}
}

func TestHostConnectorConfigExpiryAndScope(t *testing.T) {
	dir, err := os.MkdirTemp("", "nxv-config-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	secret := filepath.Join(dir, "token")
	if err = os.WriteFile(secret, []byte("host-only-fixture-0123456789abcdef"), 0600); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	t.Setenv("NEXVARIN_CONNECTOR_PROTOTYPE", "1")
	t.Setenv("NEXVARIN_CONNECTOR_SOCKET", filepath.Join(dir, "control.sock"))
	t.Setenv("NEXVARIN_CONNECTOR_ENGINE_ADDR", "127.0.0.1:8080")
	t.Setenv("NEXVARIN_CONNECTOR_ENGINE_TOKEN_FILE", secret)
	t.Setenv("NEXVARIN_CONNECTOR_PROJECT_ID", testScope.ProjectID)
	t.Setenv("NEXVARIN_CONNECTOR_REPOSITORY_ID", testScope.RepositoryID)
	for _, v := range []string{"", now.Add(-time.Hour).Format(time.RFC3339), now.Add(25 * time.Hour).Format(time.RFC3339)} {
		t.Setenv("NEXVARIN_CONNECTOR_EXPIRES_AT", v)
		if _, err := loadConnectorConfig(now); err == nil {
			t.Fatal("invalid expiry accepted")
		}
	}
	t.Setenv("NEXVARIN_CONNECTOR_EXPIRES_AT", now.Add(time.Hour).Format(time.RFC3339))
	if c, err := loadConnectorConfig(now); err != nil || c.engine.scope.ProjectID != testScope.ProjectID {
		t.Fatalf("valid config rejected: %v", err)
	}
	t.Setenv("NEXVARIN_CONNECTOR_ENGINE_ADDR", "0.0.0.0:8080")
	if _, err := loadConnectorConfig(now); err == nil {
		t.Fatal("nonloopback Engine accepted")
	}
	t.Setenv("NEXVARIN_CONNECTOR_ENGINE_ADDR", "127.0.0.1:8080")
	t.Setenv("NEXVARIN_CONNECTOR_REPOSITORY_ID", "*")
	if _, err := loadConnectorConfig(now); err == nil {
		t.Fatal("wildcard scope accepted")
	}
}
