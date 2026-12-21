package main

// Test-only adapter for the existing real Engine deployment acceptance.
// It deliberately changes only the authenticated fixture submissions; the
// Engine's independent runtime, artifact and crash-recovery assertions stay direct.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type consoleWorkflowTestClient struct {
	client       *http.Client
	origin, csrf string
}

func startConsoleWorkflowTestClient(t *testing.T, engine engineTestHTTPClient, fixture *operationStoreTestFixture) *consoleWorkflowTestClient {
	t.Helper()
	binary := requireEngineTestExecutable(t, "NEXVARIN_TEST_CONSOLE_BINARY")
	dir := t.TempDir()
	tokenFile, hashFile := filepath.Join(dir, "token"), filepath.Join(dir, "hash")
	password := engineTestToken(t)
	hashCommand := exec.Command(binary, "hash-password")
	hashCommand.Env = engineTestBaseEnv(dir)
	hashCommand.Stdin = strings.NewReader(password + "\n")
	hash, err := hashCommand.Output()
	if err != nil || os.WriteFile(tokenFile, []byte(engine.token), 0600) != nil || os.WriteFile(hashFile, hash, 0600) != nil {
		t.Fatal("could not provision disposable Console credentials")
	}
	address := engineTestListenAddress(t)
	env := append(engineTestBaseEnv(dir),
		"NEXVARIN_CONSOLE_DEV=1", "NEXVARIN_CONSOLE_LISTEN_ADDR="+address,
		"NEXVARIN_CONSOLE_ENGINE_ADDR="+strings.TrimPrefix(engine.base, "http://"),
		"NEXVARIN_CONSOLE_PROJECT_ID="+fixture.projectID,
		"NEXVARIN_CONSOLE_REPOSITORY_ID="+fixture.repositoryID,
		"NEXVARIN_CONSOLE_ENGINE_TOKEN_FILE="+tokenFile, "NEXVARIN_CONSOLE_PASSWORD_HASH_FILE="+hashFile)
	process := startEngineTestProcess(t, "console", binary, env)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	// Listener log precedes ListenAndServe, so wait for actual HTTP response.
	jar, _ := cookiejar.New(nil)
	transport := &http.Transport{Proxy: nil}
	t.Cleanup(transport.CloseIdleConnections)
	c := &consoleWorkflowTestClient{client: &http.Client{Transport: transport, Jar: jar, Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, origin: "http://" + address}
	for {
		process.assertAlive(t)
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, c.origin+"/login", nil)
		resp, err := c.client.Do(req)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				break
			}
		}
		select {
		case <-ctx.Done():
			t.Fatal("Console startup not confirmed")
		case <-time.After(50 * time.Millisecond):
		}
	}
	body, _ := json.Marshal(map[string]string{"password": password})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, c.origin+"/console/api/v1/session", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", c.origin)
	resp, err := c.client.Do(req)
	if err != nil {
		t.Fatal("Console login unavailable")
	}
	defer resp.Body.Close()
	var session struct {
		Authenticated bool   `json:"authenticated"`
		CSRF          string `json:"csrfToken"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&session) != nil || !session.Authenticated || session.CSRF == "" {
		t.Fatal("Console login failed")
	}
	c.csrf = session.CSRF
	return c
}
func (c *consoleWorkflowTestClient) submit(ctx context.Context, path, key string, body []byte) (int, http.Header, []byte, error) {
	route := "/console/api" + path
	// For the initial deploy and its replay, verify the UI's bounded
	// eligibility contract separately. All durable execution remains Engine-owned.
	var intent struct {
		OperationType string `json:"operationType"`
		ArtifactID    string `json:"artifactId"`
	}
	if json.Unmarshal(body, &intent) != nil {
		return 0, nil, nil, fmt.Errorf("invalid test intent")
	}
	if intent.OperationType == "deploy" {
		eligibility := strings.TrimSuffix(route, "/operations") + "/artifacts/" + intent.ArtifactID + "/deployment-eligibility"
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, c.origin+eligibility, nil)
		resp, err := c.client.Do(req)
		if err != nil {
			return 0, nil, nil, err
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			return 0, nil, nil, fmt.Errorf("Console artifact eligibility returned %d", resp.StatusCode)
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.origin+route, bytes.NewReader(body))
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", c.origin)
	req.Header.Set("X-CSRF-Token", c.csrf)
	digest := sha256.Sum256([]byte(key))
	req.Header.Set("Idempotency-Key", hex.EncodeToString(digest[:]))
	resp, err := c.client.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, resp.Header, data, err
}
