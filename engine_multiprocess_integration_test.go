package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const engineProcessDiagnosticLimit = 16 << 10

// Retain a bounded tail of process output. Engine processes are queried only
// for allowlisted lifecycle messages; raw credential-bearing output is never logged.
type engineProcessOutput struct {
	mu   sync.Mutex
	tail []byte
}

func (output *engineProcessOutput) Write(data []byte) (int, error) {
	output.mu.Lock()
	defer output.mu.Unlock()
	n := len(data)
	if n >= engineProcessDiagnosticLimit {
		output.tail = append(output.tail[:0], data[n-engineProcessDiagnosticLimit:]...)
		return n, nil
	}
	if excess := len(output.tail) + n - engineProcessDiagnosticLimit; excess > 0 {
		copy(output.tail, output.tail[excess:])
		output.tail = output.tail[:len(output.tail)-excess]
	}
	output.tail = append(output.tail, data...)
	return n, nil
}

func (output *engineProcessOutput) sawMessage(expected string) bool {
	output.mu.Lock()
	defer output.mu.Unlock()
	for _, line := range bytes.Split(output.tail, []byte{'\n'}) {
		var entry struct {
			Message string `json:"msg"`
		}
		if json.Unmarshal(line, &entry) == nil && entry.Message == expected {
			return true
		}
	}
	return false
}

// startupDiagnostic is restricted to infrastructure processes started before
// secrets or application inputs are supplied. Never call it for engine
// API, worker or ingress process output.
func (output *engineProcessOutput) startupDiagnostic() string {
	output.mu.Lock()
	defer output.mu.Unlock()
	return string(output.tail)
}

// The pinned BuildKit release reports SIGTERM as an error after stopping its
// gRPC server. RootlessKit propagates that exit status. Do not accept any
// other nonzero result or expose raw post-build process output in test logs.
func (output *engineProcessOutput) buildKitShutdownDiagnostic() string {
	output.mu.Lock()
	defer output.mu.Unlock()
	return string(output.tail)
}

func expectedBuildKitTermination(exitCode int, diagnostic string) bool {
	if exitCode != 1 {
		return false
	}
	var stopping, terminated, wrapperExit bool
	for _, line := range strings.Split(diagnostic, "\n") {
		if strings.Contains(line, `level=info msg="stopping server"`) {
			stopping = true
		}
		if stopping && line == "buildkitd: got SIGTERM/SIGINT, forcing shutdown" {
			terminated = true
		}
		if terminated && line == "[rootlesskit:parent] error: child exited: exit status 1" {
			wrapperExit = true
		}
	}
	return stopping && terminated && wrapperExit
}

func TestExpectedBuildKitTermination(t *testing.T) {
	const valid = "time=2026-12-19T00:00:00Z level=info msg=\"stopping server\"\n" +
		"buildkitd: got SIGTERM/SIGINT, forcing shutdown\n" +
		"[rootlesskit:parent] error: child exited: exit status 1\n"
	for _, tc := range []struct {
		name string
		code int
		log  string
		want bool
	}{
		{"expected", 1, valid, true},
		{"wrong exit", 2, valid, false},
		{"unrelated failure", 1, "buildkitd: permission denied", false},
		{"missing stopping", 1, strings.ReplaceAll(valid, "stopping server", "started server"), false},
		{"missing wrapper", 1, strings.ReplaceAll(valid, "[rootlesskit:parent]", "[rootlesskit:child ]"), false},
		{"missing termination", 1, strings.ReplaceAll(valid, "got SIGTERM/SIGINT, forcing shutdown", "unknown failure"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := expectedBuildKitTermination(tc.code, tc.log); got != tc.want {
				t.Fatalf("accepted termination = %v, want %v", got, tc.want)
			}
		})
	}
}

type engineTestProcess struct {
	name                      string
	command                   *exec.Cmd
	done                      chan struct{}
	waitErr                   error
	output                    engineProcessOutput
	stopped                   bool
	acceptBuildKitTermination bool
}

func startEngineTestProcess(t *testing.T, name, binary string, environment []string, args ...string) *engineTestProcess {
	t.Helper()
	process := &engineTestProcess{
		name:    name,
		command: exec.Command(binary, args...),
		done:    make(chan struct{}),
	}
	process.command.Env = environment
	process.command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	process.command.WaitDelay = 5 * time.Second
	process.command.Stdout = &process.output
	process.command.Stderr = &process.output
	if err := process.command.Start(); err != nil {
		t.Fatalf("start %s process: %v", name, err)
	}
	go func() {
		process.waitErr = process.command.Wait()
		close(process.done)
	}()
	t.Cleanup(func() { process.stop(t) })
	return process
}

func (process *engineTestProcess) assertAlive(t *testing.T) {
	t.Helper()
	select {
	case <-process.done:
		t.Fatalf("%s exited before shutdown: %v", process.name, process.waitErr)
	default:
	}
}

func (process *engineTestProcess) stop(t *testing.T) {
	t.Helper()
	if process.stopped {
		return
	}
	process.stopped = true
	select {
	case <-process.done:
		t.Errorf("%s exited before supervised shutdown: %v", process.name, process.waitErr)
		return
	default:
	}
	signalErr := process.command.Process.Signal(syscall.SIGTERM)
	if signalErr != nil && !errors.Is(signalErr, os.ErrProcessDone) {
		t.Errorf("signal %s: %v", process.name, signalErr)
	}
	timer := time.NewTimer(20 * time.Second)
	defer timer.Stop()
	select {
	case <-process.done:
		if process.waitErr != nil {
			var exitErr *exec.ExitError
			if !process.acceptBuildKitTermination || signalErr != nil ||
				!errors.As(process.waitErr, &exitErr) ||
				!expectedBuildKitTermination(exitErr.ExitCode(), process.output.buildKitShutdownDiagnostic()) {
				t.Errorf("%s did not exit cleanly: %v", process.name, process.waitErr)
			}
		}
	case <-timer.C:
		t.Errorf("%s exceeded graceful shutdown deadline", process.name)
		_ = syscall.Kill(-process.command.Process.Pid, syscall.SIGKILL)
		select {
		case <-process.done:
		case <-time.After(5 * time.Second):
			t.Errorf("%s could not be reaped within deadline", process.name)
		}
	}
}

// waitForStartup identifies the actual engine's startup message and checks
// process liveness. It is NOT a worker or ingress readiness assertion.
func (process *engineTestProcess) waitForStartup(t *testing.T, ctx context.Context, message string) {
	t.Helper()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		process.assertAlive(t)
		if process.output.sawMessage(message) {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("%s did not report startup before deadline", process.name)
		case <-ticker.C:
		}
	}
}

func engineTestBaseEnv(home string) []string {
	return []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"LC_ALL=C",
	}
}

func engineTestListenAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return address
}

func engineTestToken(t *testing.T) string {
	t.Helper()
	var token [32]byte
	if _, err := rand.Read(token[:]); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(token[:])
}

type engineTestHTTPClient struct {
	client *http.Client
	base   string
	token  string
}

func newEngineTestHTTPClient(t *testing.T, address, token string) engineTestHTTPClient {
	t.Helper()
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	return engineTestHTTPClient{
		client: &http.Client{
			Transport: transport,
			Timeout:   2 * time.Second,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		base:  "http://" + address,
		token: token,
	}
}

func (api engineTestHTTPClient) request(ctx context.Context, method, path string, authorized bool, key string, body []byte) (int, http.Header, []byte, error) {
	request, err := http.NewRequestWithContext(ctx, method, api.base+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, nil, err
	}
	if authorized {
		request.Header.Set("Authorization", "Bearer "+api.token)
	}
	if key != "" {
		request.Header.Set("Idempotency-Key", key)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := api.client.Do(request)
	if err != nil {
		return 0, nil, nil, err
	}
	defer response.Body.Close()
	content, err := io.ReadAll(io.LimitReader(response.Body, 1<<20+1))
	if err == nil && len(content) > 1<<20 {
		err = errors.New("engine API response exceeds diagnostic limit")
	}
	return response.StatusCode, response.Header, content, err
}

func (api engineTestHTTPClient) waitReady(t *testing.T, ctx context.Context, process *engineTestProcess) {
	t.Helper()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		process.assertAlive(t)
		live, _, liveBody, liveErr := api.request(ctx, http.MethodGet, "/health/live", false, "", nil)
		ready, _, readyBody, readyErr := api.request(ctx, http.MethodGet, "/health/ready", false, "", nil)
		var liveHealth, readyHealth healthResponse
		if liveErr == nil && readyErr == nil && live == http.StatusOK && ready == http.StatusOK &&
			json.Unmarshal(liveBody, &liveHealth) == nil && json.Unmarshal(readyBody, &readyHealth) == nil &&
			liveHealth.Status == "ok" && readyHealth.Status == "ok" {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("API did not demonstrate HTTP liveness and database readiness")
		case <-ticker.C:
		}
	}
}

func requireEmptyEngineTestWorkQueue(t *testing.T, ctx context.Context, fixture *operationStoreTestFixture) {
	t.Helper()
	var empty bool
	if err := fixture.pool.QueryRow(ctx,
		"SELECT NOT EXISTS (SELECT 1 FROM operations) AND NOT EXISTS (SELECT 1 FROM deployments) AND NOT EXISTS (SELECT 1 FROM deployment_routes)",
	).Scan(&empty); err != nil || !empty {
		t.Fatal("refusing to start engine against a database with preexisting operations, deployments or routes")
	}
}

func configuredEngineTestBinary(t *testing.T) string {
	t.Helper()
	binary := os.Getenv("NEXVARIN_ENGINE_TEST_BINARY")
	if binary == "" {
		t.Skip("NEXVARIN_ENGINE_TEST_BINARY is not set")
	}
	info, err := os.Stat(binary)
	if !filepath.IsAbs(binary) || err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		t.Fatal("NEXVARIN_ENGINE_TEST_BINARY must name an absolute executable file")
	}
	return binary
}

type engineTestOrchestrator struct {
	api     engineTestHTTPClient
	control *engineTestProcess
	ingress *engineTestProcess
	worker  *engineTestProcess
	caddy   *caddyAdminIntegration
}

func startEngineTestOrchestrator(t *testing.T, binary string, fixture *operationStoreTestFixture, workerEnv []string) engineTestOrchestrator {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	requireEmptyEngineTestWorkQueue(t, ctx, fixture)

	caddy := startCaddyAdminIntegration(t)
	serverRoutes, _ := caddy.readServerRoutes(t)
	if len(caddyAdminIntegrationNamespaceRoutes(t, serverRoutes)) != 0 {
		t.Fatal("Caddy fixture has unexpected NEXVARIN routes at startup")
	}
	address := engineTestListenAddress(t)
	token := engineTestToken(t)
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	control := startEngineTestProcess(t, "api", binary, append(
		engineTestBaseEnv(t.TempDir()),
		"NEXVARIN_PROCESS=api",
		"DATABASE_URL="+databaseURL,
		"NEXVARIN_LISTEN_ADDR="+address,
		"NEXVARIN_API_TOKEN="+token,
		"NEXVARIN_API_SUBJECT="+fixture.requestedBy,
	))
	api := newEngineTestHTTPClient(t, address, token)
	control.waitForStartup(t, ctx, "control API listening")
	api.waitReady(t, ctx, control)

	var worker *engineTestProcess
	if workerEnv != nil {
		worker = startEngineTestProcess(t, "worker", binary, workerEnv)
		worker.waitForStartup(t, ctx, "operation worker starting")
	}

	ingress := startEngineTestProcess(t, "ingress", binary, append(
		engineTestBaseEnv(t.TempDir()),
		"NEXVARIN_PROCESS=ingress",
		"DATABASE_URL="+databaseURL,
		"NEXVARIN_CADDY_ADMIN_SOCKET="+caddy.socketPath,
		"NEXVARIN_CADDY_SERVER_NAME=nexvarin",
		"NEXVARIN_PREVIEW_SUFFIX=preview.example.test",
		"NEXVARIN_INGRESS_WORKER_ID=multiprocess-ingress",
	))
	ingress.waitForStartup(t, ctx, "deployment route ingress controller starting")
	control.assertAlive(t)
	ingress.assertAlive(t)
	if worker != nil {
		worker.assertAlive(t)
	}
	return engineTestOrchestrator{
		api:     api,
		control: control,
		ingress: ingress,
		worker:  worker,
		caddy:   caddy,
	}
}

func TestEngineProcessOrchestratorIntegration(t *testing.T) {
	binary := configuredEngineTestBinary(t)
	fixture := newOperationStoreTestFixture(t)

	engine := startEngineTestOrchestrator(t, binary, fixture, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	path := "/v1/projects/" + fixture.projectID + "/repositories/" + fixture.repositoryID + "/operations"
	status, _, _, err := engine.api.request(ctx, http.MethodGet, path, false, "", nil)
	if err != nil || status != http.StatusUnauthorized {
		t.Fatalf("unauthenticated API request: status %d, error %v", status, err)
	}
	status, _, body, err := engine.api.request(ctx, http.MethodGet, path, true, "", nil)
	var result operationListResult
	if err != nil || status != http.StatusOK || json.Unmarshal(body, &result) != nil || len(result.Items) != 0 {
		t.Fatalf("authenticated API operation list: status %d, error %v", status, err)
	}
	engine.control.assertAlive(t)
	engine.ingress.assertAlive(t)
	engine.ingress.stop(t)
	engine.control.stop(t)
	if !engine.ingress.output.sawMessage("deployment route ingress controller stopped cleanly") ||
		!engine.control.output.sawMessage("control API stopped cleanly") {
		t.Error("engine processes did not report graceful shutdown")
	}
}

func requireEngineTestExecutable(t *testing.T, name string) string {
	t.Helper()
	value := os.Getenv(name)
	info, err := os.Stat(value)
	if !filepath.IsAbs(value) || err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("%s must be an absolute executable file", name)
	}
	return value
}

// The BuildKit-specific gate is opt-in until pinned rootless BuildKit and
// RootlessKit binaries are provisioned for the isolated test runner.
func startEngineTestBuildKit(t *testing.T) (*engineTestProcess, string, string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Fatal("BuildKit integration must run as a non-root user")
	}
	// BuildKit uses USER to select its rootless configuration defaults.
	// Resolve the actual runner identity rather than inheriting arbitrary
	// shell environment values into the isolated daemon.
	runner, err := user.Current()
	if err != nil || runner.Username == "" || runner.Username == "root" || runner.Uid == "0" {
		t.Fatal("could not establish the non-root BuildKit runner identity")
	}
	rootlesskit := requireEngineTestExecutable(t, "NEXVARIN_TEST_ROOTLESSKIT")
	buildkitd := requireEngineTestExecutable(t, "NEXVARIN_TEST_BUILDKITD")
	buildctl := requireEngineTestExecutable(t, "NEXVARIN_TEST_BUILDCTL")
	root, err := os.MkdirTemp("", "nx-buildkit-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Errorf("clean isolated BuildKit state: %v", err)
		}
	})
	runtimeDir := filepath.Join(root, "runtime")
	if err := os.Mkdir(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	address := "unix://" + filepath.Join(root, "buildkit.sock")
	environment := append(engineTestBaseEnv(home),
		"USER="+runner.Username,
		"XDG_RUNTIME_DIR="+runtimeDir,
	)
	process := startEngineTestProcess(t, "rootless BuildKit", rootlesskit, environment,
		"--state-dir="+filepath.Join(root, "rootlesskit"),
		"--net=slirp4netns", "--copy-up=/etc", "--disable-host-loopback", "--",
		buildkitd, "--rootless", "--root", filepath.Join(root, "state"),
		"--addr", address, "--otel-socket-path", filepath.Join(runtimeDir, "otel-grpc.sock"),
		"--oci-worker=true", "--containerd-worker=false",
		"--oci-worker-snapshotter=native",
	)

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-process.done:
			t.Fatalf("rootless BuildKit exited during startup: %v; bounded startup diagnostic: %q", process.waitErr, process.output.startupDiagnostic())
		default:
		}
		probeContext, cancelProbe := context.WithTimeout(ctx, 2*time.Second)
		probe := exec.CommandContext(probeContext, buildctl, "--addr", address, "debug", "workers")
		probe.Env = environment
		output, err := probe.Output()
		cancelProbe()
		// A successful RPC listing at least one worker is required. The
		// daemon is launched under RootlessKit with sandboxing enabled.
		if err == nil && len(strings.Split(strings.TrimSpace(string(output)), "\n")) >= 2 {
			process.acceptBuildKitTermination = true
			return process, address, buildctl
		}
		select {
		case <-ctx.Done():
			t.Fatalf("rootless BuildKit did not report an available worker; bounded startup diagnostic: %q", process.output.startupDiagnostic())
		case <-ticker.C:
		}
	}
}

func TestEngineMultiProcessBuildIntegration(t *testing.T) {
	if os.Getenv("NEXVARIN_ENGINE_BUILD_INTEGRATION") != "1" {
		t.Skip("rootless BuildKit multi-process build integration is opt-in")
	}
	if os.Getenv("NEXVARIN_ENGINE_TEST_BINARY") == "" ||
		os.Getenv("NEXVARIN_HTTPS_GIT_INTEGRATION") != "1" ||
		os.Getenv("TEST_DATABASE_URL") == "" || os.Getenv("CADDY_TEST_BINARY") == "" {
		t.Fatal("multi-process build integration prerequisites are not configured")
	}
	binary := configuredEngineTestBinary(t)
	git := startControlledGitFixture(t)
	buildkit, address, buildctl := startEngineTestBuildKit(t)
	fixture := newOperationStoreTestFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()
	if _, err := fixture.pool.Exec(ctx, "UPDATE repositories SET canonical_url=$1 WHERE id=$2::uuid", controlledGitFixtureURL, fixture.repositoryID); err != nil {
		t.Fatal("configure fixture repository URL")
	}
	podman := requireEngineTestExecutable(t, "NEXVARIN_PODMAN_PATH")
	artifacts := t.TempDir()
	workerEnv := append(engineTestBaseEnv(t.TempDir()),
		"NEXVARIN_PROCESS=worker",
		"DATABASE_URL="+os.Getenv("TEST_DATABASE_URL"),
		"NEXVARIN_WORKER_ID=multiprocess-build-worker",
		"NEXVARIN_BUILDKIT_PATH="+buildctl,
		"NEXVARIN_BUILDKIT_ADDRESS="+address,
		"NEXVARIN_ARTIFACT_DIRECTORY="+artifacts,
		"NEXVARIN_PODMAN_PATH="+podman,
		"NEXVARIN_GIT_CA_FILE="+git.caPath,
	)
	engine := startEngineTestOrchestrator(t, binary, fixture, workerEnv)
	path := "/v1/projects/" + fixture.projectID + "/repositories/" + fixture.repositoryID
	body, err := json.Marshal(map[string]string{"operationType": "build", "sourceRevision": git.revision})
	if err != nil {
		t.Fatal(err)
	}
	status, _, _, err := engine.api.request(ctx, http.MethodPost, path+"/operations", false, "fixture-build", body)
	if err != nil || status != http.StatusUnauthorized {
		t.Fatalf("unauthorized build submission: status %d, error %v", status, err)
	}
	status, header, response, err := engine.api.request(ctx, http.MethodPost, path+"/operations", true, "fixture-build", body)
	var operation operationRecord
	if err != nil || status != http.StatusAccepted || header.Get("Idempotency-Replayed") != "false" ||
		json.Unmarshal(response, &operation) != nil || operation.ID == "" ||
		operation.ProjectID != fixture.projectID || operation.RepositoryID != fixture.repositoryID ||
		operation.SourceRevision == nil || *operation.SourceRevision != git.revision {
		t.Fatalf("authenticated build was not durably accepted: status %d, error %v", status, err)
	}
	status, header, response, err = engine.api.request(ctx, http.MethodPost, path+"/operations", true, "fixture-build", body)
	var replay operationRecord
	if err != nil || status != http.StatusOK || header.Get("Idempotency-Replayed") != "true" ||
		json.Unmarshal(response, &replay) != nil || replay.ID != operation.ID {
		t.Fatal("build idempotency replay did not return the same operation")
	}

	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		for _, process := range []*engineTestProcess{engine.control, engine.worker, engine.ingress, buildkit} {
			process.assertAlive(t)
		}
		status, _, response, err = engine.api.request(ctx, http.MethodGet, "/v1/operations/"+operation.ID, true, "", nil)
		var observed operationRecord
		if err != nil || status != http.StatusOK || json.Unmarshal(response, &observed) != nil || observed.ID != operation.ID {
			t.Fatalf("inspect build operation: status %d, error %v", status, err)
		}
		if string(observed.Status) == "succeeded" {
			break
		}
		switch string(observed.Status) {
		case "failed", "needs_reconciliation", "cancelled":
			t.Fatalf("build operation reached unsuccessful state %q (attempt %d)", observed.Status, observed.AttemptCount)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("build did not complete; last observed state %q", observed.Status)
		case <-ticker.C:
		}
	}

	status, _, response, err = engine.api.request(ctx, http.MethodGet, path+"/artifacts", true, "", nil)
	var result artifactListResult
	if err != nil || status != http.StatusOK || json.Unmarshal(response, &result) != nil || len(result.Items) != 1 || result.NextCursor != nil {
		t.Fatalf("inspect verified build artifact: status %d, error %v", status, err)
	}
	artifact := result.Items[0]
	if artifact.ID == "" || artifact.BuildOperationID != operation.ID || artifact.SourceRevision != git.revision ||
		artifact.ProjectID != fixture.projectID || artifact.RepositoryID != fixture.repositoryID ||
		artifact.ArtifactKind != "oci_image" || artifact.VerificationStatus != "verified" {
		t.Fatal("artifact API did not return the expected verified BuildKit artifact")
	}
	digest, ok := strings.CutPrefix(artifact.ContentDigest, "sha256:")
	if decoded, err := hex.DecodeString(digest); !ok || err != nil || len(decoded) != sha256.Size {
		t.Fatal("artifact digest is invalid")
	}
	file, err := os.Open(filepath.Join(artifacts, "sha256", digest+".oci.tar"))
	if err != nil {
		t.Fatal("verified artifact is absent from isolated storage")
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil || hex.EncodeToString(hash.Sum(nil)) != digest {
		t.Fatal("stored archive bytes do not match the API artifact digest")
	}
	t.Log("verified API-created build and stored OCI artifact SHA-256")
	engine.worker.stop(t)
	engine.ingress.stop(t)
	engine.control.stop(t)
	buildkit.stop(t)
}
