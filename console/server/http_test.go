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
	if w.Code != 400 || calls.Load() != 0 {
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
	w = req(a, "GET", apiRepoPath()+"/deployments/"+operationID+"/stop", "", c, "", "")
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

func TestSubmissionRoutesStrictAndReplay(t *testing.T) {
	var calls atomic.Int32
	a := appFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			t.Error("unexpected discovery on replay")
			w.WriteHeader(500)
			return
		}
		if r.Header.Get("Idempotency-Key") != strings.Repeat("a", 64) {
			t.Error("key changed")
		}
		n := calls.Add(1)
		if n == 1 {
			w.Header().Set("Idempotency-Replayed", "false")
			writeJSON(w, 202, opFixture(testScope, operationID, "queued", "build"))
			return
		}
		if n == 2 {
			w.Header().Set("Idempotency-Replayed", "true")
			writeJSON(w, 200, opFixture(testScope, operationID, "queued", "build"))
			return
		}
		w.WriteHeader(409)
	})
	c, csrf := loginFixture(t, a)
	path := apiRepoPath() + "/operations"
	body := fmt.Sprintf(`{"operationType":"build","sourceRevision":%q}`, testRevision)
	send := func(path, body, origin, token string, cookie *http.Cookie, keys ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", a.cfg.origin+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", origin)
		r.Header.Set("X-CSRF-Token", token)
		for _, k := range keys {
			r.Header.Add("Idempotency-Key", k)
		}
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		a.ServeHTTP(w, r)
		return w
	}
	key := strings.Repeat("a", 64)
	if w := send(path, body, a.cfg.origin, csrf, nil, key); w.Code != 401 {
		t.Fatalf("auth %d", w.Code)
	}
	if w := send(path, body, a.cfg.origin, "wrong", c, key); w.Code != 403 {
		t.Fatalf("csrf %d", w.Code)
	}
	if w := send(path, body, "https://foreign.test", csrf, c, key); w.Code != 403 {
		t.Fatalf("origin %d", w.Code)
	}
	if w := send(strings.Replace(path, testScope.RepositoryID, anotherID, 1), body, a.cfg.origin, csrf, c, key); w.Code != 404 {
		t.Fatalf("scope %d", w.Code)
	}
	if w := send(path, body, a.cfg.origin, csrf, c, key, key); w.Code != 400 {
		t.Fatalf("duplicate key %d", w.Code)
	}
	for _, bad := range []string{`{"operationType":"cleanup"}`, `{"operationType":"build","sourceRevision":"main"}`, `{"operationType":"deploy","artifactId":"40000000-0000-4000-8000-000000000001","applicationPort":65536}`, `{"operationType":"build","operationType":"build"}`, body + " {}", strings.Replace(body, "sourceRevision", "SourceRevision", 1)} {
		if w := send(path, bad, a.cfg.origin, csrf, c, key); w.Code != 422 {
			t.Fatalf("invalid intent %d", w.Code)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("invalid request reached Engine")
	}
	for i, want := range []int{202, 200, 409} {
		w := send(path, body, a.cfg.origin, csrf, c, key)
		if w.Code != want {
			t.Fatalf("response %d want %d", w.Code, want)
		}
		if i < 2 && (!strings.Contains(w.Body.String(), operationID) || strings.Contains(w.Body.String(), testToken)) {
			t.Fatal("invalid acceptance")
		}
	}
}

func TestDeploymentEligibility(t *testing.T) {
	a := appFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/artifacts/"+artifactID) {
			writeJSON(w, 200, artifactFixture(testScope))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/artifacts") {
			writeJSON(w, 200, map[string]any{"items": []any{artifactFixture(testScope)}})
			return
		}
		if strings.HasSuffix(r.URL.Path, operationID) {
			writeJSON(w, 200, opFixture(testScope, operationID, "succeeded", "build"))
			return
		}
		w.WriteHeader(404)
	})
	c, _ := loginFixture(t, a)
	w := req(a, "GET", apiRepoPath()+"/artifacts/"+artifactID+"/deployment-eligibility", "", c, "", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), artifactID) || strings.Contains(w.Body.String(), "/private/path") {
		t.Fatal("eligibility failed")
	}
	w = req(a, "GET", apiRepoPath()+"/artifacts/"+anotherID+"/deployment-eligibility", "", c, "", "")
	if w.Code != 404 {
		t.Fatal("absent artifact offered")
	}
}

func TestDeploymentReplaySurvivesUnavailableDiscovery(t *testing.T) {
	var posts atomic.Int32
	a := appFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			t.Error("mutable preflight rerun")
			w.WriteHeader(503)
			return
		}
		if posts.Add(1) == 1 {
			w.Header().Set("Idempotency-Replayed", "false")
			writeJSON(w, 202, opFixture(testScope, operationID, "queued", "deploy"))
			return
		}
		w.Header().Set("Idempotency-Replayed", "true")
		writeJSON(w, 200, opFixture(testScope, operationID, "needs_reconciliation", "deploy"))
	})
	c, csrf := loginFixture(t, a)
	for _, want := range []int{202, 200} {
		r := httptest.NewRequest("POST", a.cfg.origin+apiRepoPath()+"/operations", strings.NewReader(fmt.Sprintf(`{"operationType":"deploy","artifactId":%q,"applicationPort":8080}`, artifactID)))
		r.AddCookie(c)
		r.Header.Set("Origin", a.cfg.origin)
		r.Header.Set("X-CSRF-Token", csrf)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Idempotency-Key", strings.Repeat("b", 64))
		w := httptest.NewRecorder()
		a.ServeHTTP(w, r)
		if w.Code != want || !strings.Contains(w.Body.String(), operationID) {
			t.Fatalf("deploy replay %d", w.Code)
		}
	}
}
