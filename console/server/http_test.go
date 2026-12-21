package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var testScope = Scope{"10000000-0000-4000-8000-000000000001", "20000000-0000-4000-8000-000000000001", "Test project", "Test repository"}

const operationID = "30000000-0000-4000-8000-000000000001"
const anotherID = "30000000-0000-4000-8000-000000000002"
const artifactID = "40000000-0000-4000-8000-000000000001"
const testRevision = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const testToken = "engine-secret-fixture"
const testDate = "2026-12-21T07:00:00Z"

func opFixture(scope Scope, id, status, kind string) map[string]any {
	return map[string]any{"id": id, "projectId": scope.ProjectID, "repositoryId": scope.RepositoryID, "operationType": kind, "status": status, "sourceRevision": testRevision, "attemptCount": 1, "maxAttempts": 3, "createdAt": testDate, "updatedAt": testDate, "errorSummary": testToken, "errorCode": "private-provider-error", "unexpected": "private-field"}
}
func artifactFixture(scope Scope) map[string]any {
	return map[string]any{"id": artifactID, "projectId": scope.ProjectID, "repositoryId": scope.RepositoryID, "buildOperationId": operationID, "sourceRevision": testRevision, "artifactKind": "oci_image", "contentDigest": "sha256:" + strings.Repeat("b", 64), "verificationStatus": "verified", "verifiedAt": testDate, "createdAt": testDate, "imageReference": "/private/path"}
}
func apiRepoPath() string {
	return apiPrefix + "/projects/" + testScope.ProjectID + "/repositories/" + testScope.RepositoryID
}
func req(a *app, method, path, body string, cookie *http.Cookie, origin, csrf string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, a.cfg.origin+path, strings.NewReader(body))
	if cookie != nil {
		r.AddCookie(cookie)
	}
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	if csrf != "" {
		r.Header.Set("X-CSRF-Token", csrf)
	}
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	a.ServeHTTP(w, r)
	return w
}
func appFixture(t *testing.T, handler http.HandlerFunc) *app {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return newApp(config{listen: "127.0.0.1:4173", origin: "http://127.0.0.1:4173", engineOrigin: server.URL, engineToken: testToken, scope: testScope, password: testHash(t)})
}
func loginFixture(t *testing.T, a *app) (*http.Cookie, string) {
	t.Helper()
	w := req(a, "POST", apiPrefix+"/session", fmt.Sprintf("{\"password\":%q}", testPassword), nil, a.cfg.origin, "")
	if w.Code != 200 {
		t.Fatalf("login: %d %s", w.Code, w.Body.String())
	}
	cookies := w.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatal("session cookie missing")
	}
	var s sessionResponse
	if err := json.Unmarshal(w.Body.Bytes(), &s); err != nil || !s.Authenticated || s.CSRFToken == "" {
		t.Fatal("session metadata missing")
	}
	return cookies[0], s.CSRFToken
}
func TestHTTPAuthOriginCSRFAndSecurityHeaders(t *testing.T) {
	var calls atomic.Int32
	a := appFixture(t, func(w http.ResponseWriter, r *http.Request) { calls.Add(1); t.Errorf("unexpected Engine call") })
	w := req(a, "GET", apiRepoPath()+"/operations", "", nil, "", "")
	if w.Code != 401 || w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Fatal("unprotected response")
	}
	for _, origin := range []string{"", "https://attacker.test", "http://localhost:4173"} {
		w = req(a, "POST", apiPrefix+"/session", `{"password":"fixture-only-password"}`, nil, origin, "")
		if w.Code != 403 {
			t.Fatal("foreign origin accepted")
		}
	}
	for _, body := range []string{`{"password":"fixture-only-password","password":"fixture-only-password"}`, `{"password":null}`, `{"password":"fixture-only-password","scope":"foo"}`, `{"password":"fixture-only-password"} {}`, `[]`} {
		w = req(a, "POST", apiPrefix+"/session", body, nil, a.cfg.origin, "")
		if w.Code != 400 {
			t.Fatalf("invalid JSON accepted: %d", w.Code)
		}
	}
	c, csrf := loginFixture(t, a)
	if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Domain != "" || c.Path != "/" || c.Secure {
		t.Fatal("development cookie attributes incorrect")
	}
	w = req(a, "GET", apiPrefix+"/repositories", "", c, "", "")
	if w.Code != 200 || strings.Contains(w.Body.String(), testToken) {
		t.Fatal("private scope response")
	}
	for _, token := range []string{"", "wrong"} {
		w = req(a, "DELETE", apiPrefix+"/session", "", c, a.cfg.origin, token)
		if w.Code != 403 {
			t.Fatal("missing csrf accepted")
		}
	}
	w = req(a, "POST", apiRepoPath()+"/operations", `{"operationType":"build"}`, c, a.cfg.origin, csrf)
	if w.Code != 405 || calls.Load() != 0 {
		t.Fatal("mutation exposed")
	}
	w = req(a, "DELETE", apiPrefix+"/session", "", c, a.cfg.origin, csrf)
	if w.Code != 204 || w.Result().Cookies()[0].MaxAge != -1 {
		t.Fatal("logout failed")
	}
	w = req(a, "GET", apiPrefix+"/repositories", "", c, "", "")
	if w.Code != 401 {
		t.Fatal("session not revoked")
	}
	r := httptest.NewRequest("GET", "http://attacker.test/overview", nil)
	w = httptest.NewRecorder()
	a.ServeHTTP(w, r)
	if w.Code != 421 {
		t.Fatal("foreign host accepted")
	}
	w = req(a, "GET", "/overview", "", nil, "", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "NEXVARIN Console") {
		t.Fatal("SPA unavailable")
	}
}
func TestReadContractScopeAndRedaction(t *testing.T) {
	var calls atomic.Int32
	a := appFixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == "/health/live" {
			if r.Header.Get("Authorization") != "" {
				t.Error("health token leaked")
			}
			writeJSON(w, 200, map[string]string{"status": "ok"})
			return
		}
		if r.URL.Path == "/health/ready" {
			writeJSON(w, 503, map[string]string{"status": "unavailable"})
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			t.Error("missing Engine authorization")
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/operations"):
			if r.URL.Query().Get("cursor") != "opaque/+?" {
				t.Error("cursor changed")
			}
			writeJSON(w, 200, map[string]any{"items": []any{opFixture(testScope, operationID, "needs_reconciliation", "deploy")}, "nextCursor": "opaque/+?"})
		case strings.HasSuffix(r.URL.Path, "/artifacts"):
			writeJSON(w, 200, map[string]any{"items": []any{artifactFixture(testScope)}})
		case strings.HasSuffix(r.URL.Path, operationID):
			writeJSON(w, 200, opFixture(testScope, operationID, "future-status", "deploy"))
		case strings.HasSuffix(r.URL.Path, anotherID):
			other := testScope
			other.RepositoryID = anotherID
			writeJSON(w, 200, opFixture(other, anotherID, "succeeded", "build"))
		default:
			writeJSON(w, 401, map[string]string{"detail": testToken})
		}
	})
	c, _ := loginFixture(t, a)
	w := req(a, "GET", apiPrefix+"/connection", "", c, "", "")
	var conn Connection
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &conn) != nil || conn.Liveness.State != "ok" || conn.Readiness.State != "unavailable" {
		t.Fatalf("health mismatch %s", w.Body.String())
	}
	before := calls.Load()
	for _, p := range []string{apiRepoPath() + "/operations?limit=0", apiRepoPath() + "/operations?limit=20&limit=2", apiRepoPath() + "/operations?cursor=", apiRepoPath() + "/operations?url=http://evil.test"} {
		w = req(a, "GET", p, "", c, "", "")
		if w.Code != 422 {
			t.Fatalf("invalid query: %d", w.Code)
		}
	}
	w = req(a, "GET", strings.Replace(apiRepoPath(), testScope.ProjectID, anotherID, 1)+"/operations", "", c, "", "")
	if w.Code != 404 || before != calls.Load() {
		t.Fatal("scope boundary called Engine")
	}
	w = req(a, "GET", apiRepoPath()+"/operations?limit=20&cursor=opaque%2F%2B%3F", "", c, "", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "needs_reconciliation") || strings.Contains(w.Body.String(), testToken) || strings.Contains(w.Body.String(), "private-field") {
		t.Fatalf("operation response: %s", w.Body.String())
	}
	w = req(a, "GET", apiRepoPath()+"/operations/"+operationID, "", c, "", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"status":"unknown"`) {
		t.Fatal("unknown status unsafe")
	}
	w = req(a, "GET", apiRepoPath()+"/operations/"+anotherID, "", c, "", "")
	if w.Code != 404 || strings.Contains(w.Body.String(), anotherID) {
		t.Fatal("cross-scope detail exposed")
	}
	w = req(a, "GET", apiRepoPath()+"/artifacts", "", c, "", "")
	if w.Code != 200 || strings.Contains(w.Body.String(), "/private/path") || !strings.Contains(w.Body.String(), "sha256:") {
		t.Fatal("artifact scope/redaction")
	}
	w = req(a, "GET", apiRepoPath()+"/deployments", "", c, "", "")
	if w.Code != 404 {
		t.Fatal("unimplemented route exposed")
	}
}
func TestTypedSubmissionIdempotency(t *testing.T) {
	var calls atomic.Int32
	key := "1234567890abcdefghijABCDEFG"
	var first string
	a := appFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.Header.Get("Idempotency-Key") != key {
			t.Error("invalid submission")
		}
		b, _ := io.ReadAll(r.Body)
		n := calls.Add(1)
		switch n {
		case 1:
			first = string(b)
			w.Header().Set("Idempotency-Replayed", "false")
			writeJSON(w, 202, opFixture(testScope, operationID, "queued", "build"))
		case 2:
			if string(b) != first {
				t.Error("replay changed body")
			}
			w.Header().Set("Idempotency-Replayed", "true")
			writeJSON(w, 200, opFixture(testScope, operationID, "running", "build"))
		default:
			writeJSON(w, 202, opFixture(testScope, operationID, "queued", "build"))
		}
	})
	intent := BuildRequest{"build", testRevision}
	firstResult, err := a.engine.submit(context.Background(), key, intent)
	if err != nil || firstResult.Replayed {
		t.Fatal("new submission failed")
	}
	replay, err := a.engine.submit(context.Background(), key, intent)
	if err != nil || !replay.Replayed || replay.Operation.ID != firstResult.Operation.ID {
		t.Fatal("replay failed")
	}
	if _, err = a.engine.submit(context.Background(), key, intent); err == nil {
		t.Fatal("missing replay header accepted")
	}
	if _, err = a.engine.submit(context.Background(), key, BuildRequest{"build", "main"}); err == nil {
		t.Fatal("mutable revision accepted")
	}
	if _, err = a.engine.submit(context.Background(), key, DeployRequest{"deploy", artifactID, 65536}); err == nil {
		t.Fatal("invalid port accepted")
	}
	if calls.Load() != 3 {
		t.Fatal("invalid request reached Engine")
	}
}

func TestEngineFailsClosedOnInvalidOrRedirectedResponses(t *testing.T) {
	var unexpected atomic.Int32
	a := appFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/health/live":
			http.Redirect(w, r, "/redirect-target", http.StatusFound)
		case r.URL.Path == "/health/ready":
			writeJSON(w, 503, map[string]string{"status": "ok"})
		case strings.HasSuffix(r.URL.Path, "/operations"):
			other := testScope
			other.RepositoryID = anotherID
			writeJSON(w, 200, map[string]any{"items": []any{opFixture(testScope, operationID, "queued", "build"), opFixture(other, anotherID, "queued", "build")}})
		case strings.HasSuffix(r.URL.Path, "/artifacts"):
			writeJSON(w, 401, map[string]string{"detail": testToken})
		default:
			unexpected.Add(1)
			writeJSON(w, 200, map[string]string{"status": "ok"})
		}
	})
	c, _ := loginFixture(t, a)
	w := req(a, "GET", apiPrefix+"/connection", "", c, "", "")
	var conn Connection
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &conn) != nil || conn.Liveness.State != "unknown" || conn.Readiness.State != "unknown" || unexpected.Load() != 0 {
		t.Fatal("redirect or mismatched health response accepted")
	}
	w = req(a, "GET", apiRepoPath()+"/operations", "", c, "", "")
	if w.Code != 503 || strings.Contains(w.Body.String(), operationID) || strings.Contains(w.Body.String(), anotherID) {
		t.Fatal("mixed-scope page disclosed")
	}
	w = req(a, "GET", apiRepoPath()+"/artifacts", "", c, "", "")
	if w.Code != 503 || strings.Contains(w.Body.String(), testToken) || !strings.Contains(w.Body.String(), "engine_access_unavailable") {
		t.Fatal("Engine auth propagated as session failure or leaked")
	}
}

func TestSessionProbeDoesNotExtendIdleTime(t *testing.T) {
	a := appFixture(t, func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected Engine call") })
	now := a.sessions.now()
	a.sessions.now = func() time.Time { return now }
	c, _ := loginFixture(t, a)
	now = now.Add(29 * time.Minute)
	w := req(a, "GET", apiPrefix+"/session", "", c, "", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"authenticated":true`) {
		t.Fatal("probe before expiry rejected")
	}
	now = now.Add(time.Minute)
	w = req(a, "GET", apiPrefix+"/session", "", c, "", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"authenticated":false`) {
		t.Fatal("session probe extended idle expiry")
	}
}
