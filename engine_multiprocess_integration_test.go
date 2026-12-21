package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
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

// engineFailureKind emits only fixed classifications, never raw error
// strings, paths, credentials or persisted application input.
func (output *engineProcessOutput) engineFailureKind() string {
	output.mu.Lock()
	defer output.mu.Unlock()
	for _, line := range bytes.Split(output.tail, []byte{'\n'}) {
		var entry struct {
			Message string `json:"msg"`
			Error   string `json:"error"`
		}
		if json.Unmarshal(line, &entry) != nil || entry.Message != "NEXVARIN process stopped with an error" {
			continue
		}
		for _, prefix := range []string{
			"configure worker ID:",
			"configure Git CA:",
			"configure BuildKit address:",
			"configure artifact storage:",
			"BuildKit client executable was not found;",
			"Podman executable was not found;",
			"could not resolve the absolute Podman executable path",
			"could not parse DATABASE_URL;",
			"could not configure the database connection pool",
			"run operation worker:",
			"run deployment route ingress controller:",
		} {
			if strings.HasPrefix(entry.Error, prefix) {
				return prefix
			}
		}
		return "unclassified engine error"
	}
	return "no structured engine error"
}

func TestEngineFailureKindRedactsErrorDetail(t *testing.T) {
	var output engineProcessOutput
	_, _ = output.Write([]byte(`{"msg":"NEXVARIN process stopped with an error","error":"configure artifact storage: secret-detail"}`))
	if got := output.engineFailureKind(); got != "configure artifact storage:" {
		t.Fatal("engine failure classification must not reveal error details")
	}
	var unknown engineProcessOutput
	_, _ = unknown.Write([]byte(`{"msg":"NEXVARIN process stopped with an error","error":"secret-detail"}`))
	if got := unknown.engineFailureKind(); got != "unclassified engine error" {
		t.Fatal("unrecognized engine error must not be disclosed")
	}
}

// Only fixed fields are read back from the structured Podman failure log.
// Never print the raw engine tail or subprocess stderr.
func (output *engineProcessOutput) podmanFailureDiagnostic() string {
	output.mu.Lock()
	defer output.mu.Unlock()
	diagnostic := "no classified Podman command failure"
	for _, line := range bytes.Split(output.tail, []byte{'\n'}) {
		var entry struct {
			Message string `json:"msg"`
			Command string `json:"command"`
			Result  string `json:"result"`
		}
		if json.Unmarshal(line, &entry) != nil || entry.Message != "Podman command did not complete successfully" {
			continue
		}
		switch entry.Command {
		case "info", "container_exists", "container_inspect", "load", "run", "start", "port", "other":
		default:
			continue
		}
		switch entry.Result {
		case "deadline_exceeded", "cancelled", "output_wait_expired", "nonzero_exit", "execution_error":
		default:
			continue
		}
		diagnostic = entry.Command + ": " + entry.Result
	}
	return diagnostic
}

func TestEnginePodmanFailureDiagnosticRedactsDetail(t *testing.T) {
	var output engineProcessOutput
	_, _ = output.Write([]byte(`{"msg":"Podman command did not complete successfully","command":"run","result":"deadline_exceeded","detail":"secret"}` + "\n"))
	_, _ = output.Write([]byte(`{"msg":"Podman command did not complete successfully","command":"secret","result":"nonzero_exit"}`))
	if got := output.podmanFailureDiagnostic(); got != "run: deadline_exceeded" {
		t.Fatal("Podman diagnostic must contain only fixed classifications")
	}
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
		t.Fatalf("%s exited before shutdown: %v; failure kind: %s", process.name, process.waitErr, process.output.engineFailureKind())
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
	client  *http.Client
	base    string
	token   string
	console *consoleWorkflowTestClient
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
	if api.console != nil && authorized && method == http.MethodPost && (key == "fixture-build" || key == "fixture-deploy") {
		return api.console.submit(ctx, path, key, body)
	}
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
	api                engineTestHTTPClient
	controlEnvironment []string
	ingressEnvironment []string
	control            *engineTestProcess
	ingress            *engineTestProcess
	worker             *engineTestProcess
	caddy              *caddyAdminIntegration
}

func startEngineTestOrchestrator(t *testing.T, binary string, fixture *operationStoreTestFixture, workerEnv []string, caddyListenAddress string) engineTestOrchestrator {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	requireEmptyEngineTestWorkQueue(t, ctx, fixture)

	caddy := startCaddyAdminIntegrationAt(t, caddyListenAddress)
	serverRoutes, _ := caddy.readServerRoutes(t)
	if len(caddyAdminIntegrationNamespaceRoutes(t, serverRoutes)) != 0 {
		t.Fatal("Caddy fixture has unexpected NEXVARIN routes at startup")
	}
	address := engineTestListenAddress(t)
	token := engineTestToken(t)
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	controlEnvironment := append(
		engineTestBaseEnv(t.TempDir()),
		"NEXVARIN_PROCESS=api",
		"DATABASE_URL="+databaseURL,
		"NEXVARIN_LISTEN_ADDR="+address,
		"NEXVARIN_API_TOKEN="+token,
		"NEXVARIN_API_SUBJECT="+fixture.requestedBy,
	)
	control := startEngineTestProcess(t, "api", binary, controlEnvironment)
	api := newEngineTestHTTPClient(t, address, token)
	control.waitForStartup(t, ctx, "control API listening")
	api.waitReady(t, ctx, control)

	var worker *engineTestProcess
	if workerEnv != nil {
		worker = startEngineTestProcess(t, "worker", binary, workerEnv)
		worker.waitForStartup(t, ctx, "operation worker starting")
	}

	ingressEnvironment := append(
		engineTestBaseEnv(t.TempDir()),
		"NEXVARIN_PROCESS=ingress",
		"DATABASE_URL="+databaseURL,
		"NEXVARIN_CADDY_ADMIN_SOCKET="+caddy.socketPath,
		"NEXVARIN_CADDY_SERVER_NAME=nexvarin",
		"NEXVARIN_PREVIEW_SUFFIX=preview.example.test",
		"NEXVARIN_INGRESS_WORKER_ID=multiprocess-ingress",
	)
	ingress := startEngineTestProcess(t, "ingress", binary, ingressEnvironment)
	ingress.waitForStartup(t, ctx, "deployment route ingress controller starting")
	control.assertAlive(t)
	ingress.assertAlive(t)
	if worker != nil {
		worker.assertAlive(t)
	}
	return engineTestOrchestrator{
		api:                api,
		controlEnvironment: controlEnvironment,
		ingressEnvironment: ingressEnvironment,
		control:            control,
		ingress:            ingress,
		worker:             worker,
		caddy:              caddy,
	}
}

func TestEngineProcessOrchestratorIntegration(t *testing.T) {
	binary := configuredEngineTestBinary(t)
	fixture := newOperationStoreTestFixture(t)

	engine := startEngineTestOrchestrator(t, binary, fixture, nil, "127.0.0.1:0")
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
	runEngineMultiProcessBuild(t, false, false, false)
}

func TestEngineMultiProcessDeploymentIntegration(t *testing.T) {
	if os.Getenv("NEXVARIN_ENGINE_DEPLOY_INTEGRATION") != "1" {
		t.Skip("real OCI artifact deployment integration is opt-in")
	}
	runEngineMultiProcessBuild(t, true, false, false)
}

func TestEngineMultiProcessPreviewIntegration(t *testing.T) {
	if os.Getenv("NEXVARIN_ENGINE_PREVIEW_INTEGRATION") != "1" {
		t.Skip("live Caddy preview routing integration is opt-in")
	}
	runEngineMultiProcessBuild(t, true, true, false)
}

func TestEngineMultiProcessAPIRecoveryIntegration(t *testing.T) {
	if os.Getenv("NEXVARIN_ENGINE_API_RECOVERY_INTEGRATION") != "1" {
		t.Skip("live API process restart integration is opt-in")
	}
	runEngineMultiProcessBuild(t, false, false, true)
}

func runEngineMultiProcessBuild(t *testing.T, deploy, preview, recoverAPI bool) {
	t.Helper()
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
	artifacts := filepath.Join(t.TempDir(), "artifacts")
	if err := os.Mkdir(artifacts, 0o700); err != nil {
		t.Fatal("could not create private artifact directory")
	}
	baseEnv := engineTestBaseEnv(t.TempDir())
	var podmanEnv []string
	if deploy {
		podmanEnv = isolatedEnginePodmanEnvironment(t, podman)
		baseEnv = append([]string(nil), podmanEnv...)
	}
	var databaseGate *engineDatabaseGate
	if recoverAPI {
		databaseGate = startEngineDatabaseGate(t)
	}
	workerEnv := append(baseEnv,
		"NEXVARIN_PROCESS=worker",
		"DATABASE_URL="+os.Getenv("TEST_DATABASE_URL"),
		"NEXVARIN_WORKER_ID=multiprocess-build-worker",
		"NEXVARIN_BUILDKIT_PATH="+buildctl,
		"NEXVARIN_BUILDKIT_ADDRESS="+address,
		"NEXVARIN_ARTIFACT_DIRECTORY="+artifacts,
		"NEXVARIN_PODMAN_PATH="+podman,
		"NEXVARIN_GIT_CA_FILE="+git.caPath,
	)
	caddyListenAddress := "127.0.0.1:0"
	if deploy || preview {
		caddyListenAddress = engineTestListenAddress(t)
	}
	// Interrupt registration after the real exporter publishes its file.
	// The fault only rejects the original running worker's promotion.
	// The replacement decision must come from the normal recovery path.
	interruptPublication := !deploy && !recoverAPI
	if interruptPublication {
		if _, err := fixture.pool.Exec(ctx, `
			CREATE FUNCTION nx_test_interrupt_publication() RETURNS trigger LANGUAGE plpgsql AS $fault$
			BEGIN
				IF NEW.verification_status='verified' AND EXISTS (
					SELECT 1 FROM operations WHERE id=NEW.build_operation_id AND status='running'
				) THEN
					RAISE EXCEPTION 'simulated publication acknowledgement failure';
				END IF;
				RETURN NEW;
			END;
			$fault$;
			CREATE TRIGGER nx_test_interrupt_publication BEFORE UPDATE ON artifacts
			FOR EACH ROW EXECUTE FUNCTION nx_test_interrupt_publication();
		`); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			cleanup, stop := context.WithTimeout(context.Background(), 10*time.Second)
			defer stop()
			if _, err := fixture.pool.Exec(cleanup, "DROP TRIGGER nx_test_interrupt_publication ON artifacts; DROP FUNCTION nx_test_interrupt_publication()"); err != nil {
				t.Error(err)
			}
		})
	}
	engine := startEngineTestOrchestrator(t, binary, fixture, workerEnv, caddyListenAddress)
	if deploy && !preview && !recoverAPI && os.Getenv("NEXVARIN_CONSOLE_WORKFLOW_INTEGRATION") == "1" {
		engine.api.console = startConsoleWorkflowTestClient(t, engine.api, fixture)
		t.Log("real build and deploy submissions routed through authenticated Console")
	}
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
		if observed.Status == operationStatusNeedsReconciliation && !interruptPublication {
			t.Fatal("unexpected build uncertainty")
		}
		switch string(observed.Status) {
		case "failed", "cancelled":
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
	if interruptPublication {
		var count int
		if err := fixture.pool.QueryRow(ctx, `
			SELECT count(*) FROM operations o JOIN operation_events e ON e.operation_id=o.id
			WHERE o.id=$1::uuid AND o.attempt_count=1 AND o.status='succeeded'
			  AND e.from_status='needs_reconciliation' AND e.to_status='succeeded'
			  AND e.details->>'artifactId'=$2 AND e.details->>'evidence'='verified_oci_archive'
		`, operation.ID, artifact.ID).Scan(&count); err != nil || count != 1 {
			t.Fatal("missing unique recovery of published BuildKit archive")
		}
		t.Log("verified recovery of interrupted OCI registration on the original build attempt")
	}
	if recoverAPI {
		databaseGate.verifyOutage(t, fixture, &engine, binary, workerEnv, path, body, operation.ID)
		verifyEngineAPIRestart(t, fixture, &engine, buildkit, binary, path, body, operation.ID, artifact)
	}
	if deploy {
		restartEngineTestProcess(t, &engine.worker, binary, workerEnv, "operation worker starting")
		engine.control.assertAlive(t)
		engine.ingress.assertAlive(t)
		buildkit.assertAlive(t)
		var gate *engineCaddyGate
		if preview {
			gate = startEngineCaddyGate(t, engine.caddy.socketPath)
			for i, entry := range engine.ingressEnvironment {
				if strings.HasPrefix(entry, "NEXVARIN_CADDY_ADMIN_SOCKET=") {
					engine.ingressEnvironment[i] = "NEXVARIN_CADDY_ADMIN_SOCKET=" + gate.socket
				}
			}
			restartEngineTestProcess(t, &engine.ingress, binary, engine.ingressEnvironment, "deployment route ingress controller starting")
		}
		deploymentID, upstream := verifyEngineArtifactDeployment(t, fixture, engine, buildkit, podman, podmanEnv, artifact)
		if !preview {
			verifyWorkerCrashRecovery(t, fixture, &engine, binary, workerEnv, podman, podmanEnv, artifact)
		}
		if preview {
			originalID := gate.interruptIngress(t, fixture, &engine, binary, deploymentID)
			routeID := verifyEnginePreviewRoute(t, fixture, engine, buildkit, deploymentID, upstream)
			restartEngineTestProcess(t, &engine.ingress, binary, engine.ingressEnvironment, "deployment route ingress controller starting")
			if recoveredID := verifyEnginePreviewRoute(t, fixture, engine, buildkit, deploymentID, upstream); recoveredID != routeID || routeID != originalID || gate.writes.Load() != 1 {
				t.Fatal("ingress restart changed durable route identity")
			}
			t.Log("verified preview route identity and HTTP service after ingress restart")
		}
	}
	engine.worker.stop(t)
	engine.ingress.stop(t)
	engine.control.stop(t)
	buildkit.stop(t)
}

// Restart the compiled API without touching its database, worker, ingress,
// BuildKit daemon or stored artifact. This is a graceful API interruption,
// not a simulation of a worker crash or a production supervisor.
func verifyEngineAPIRestart(t *testing.T, fixture *operationStoreTestFixture, engine *engineTestOrchestrator, buildkit *engineTestProcess, binary, path string, buildBody []byte, operationID string, artifact artifactListItem) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	original := engine.control
	original.stop(t)
	select {
	case <-original.done:
		if original.waitErr != nil || !original.output.sawMessage("control API stopped cleanly") {
			t.Fatal("API did not exit cleanly before restart")
		}
	default:
		t.Fatal("original API process remains active")
	}
	assertOtherProcesses := func() {
		t.Helper()
		for _, process := range []*engineTestProcess{engine.worker, engine.ingress, buildkit} {
			process.assertAlive(t)
		}
		select {
		case <-engine.caddy.process.done:
			t.Fatal("Caddy exited during API interruption")
		default:
		}
	}
	assertOtherProcesses()
	if _, _, _, err := engine.api.request(ctx, http.MethodGet, "/health/live", false, "", nil); err == nil {
		t.Fatal("API remained reachable after its supervised process exited")
	}
	var operationCount, artifactCount int
	if err := fixture.pool.QueryRow(ctx, `
		SELECT count(*) FROM operations WHERE id=$1::uuid AND project_id=$2::uuid
		    AND repository_id=$3::uuid AND status='succeeded'
	`, operationID, fixture.projectID, fixture.repositoryID).Scan(&operationCount); err != nil || operationCount != 1 {
		t.Fatal("durable successful operation not preserved while API was offline")
	}
	if err := fixture.pool.QueryRow(ctx, `
		SELECT count(*) FROM artifacts WHERE id=$1::uuid AND build_operation_id=$2::uuid
		    AND project_id=$3::uuid AND repository_id=$4::uuid AND content_digest=$5
		    AND verification_status='verified'
	`, artifact.ID, operationID, fixture.projectID, fixture.repositoryID, artifact.ContentDigest).Scan(&artifactCount); err != nil || artifactCount != 1 {
		t.Fatal("durable verified artifact not preserved while API was offline")
	}
	engine.control = startEngineTestProcess(t, "api", binary, engine.controlEnvironment)
	engine.control.waitForStartup(t, ctx, "control API listening")
	engine.api.waitReady(t, ctx, engine.control)
	assertOtherProcesses()
	status, _, _, err := engine.api.request(ctx, http.MethodGet, "/v1/operations/"+operationID, false, "", nil)
	if err != nil || status != http.StatusUnauthorized {
		t.Fatal("restarted API did not preserve authentication")
	}
	status, _, response, err := engine.api.request(ctx, http.MethodGet, "/v1/operations/"+operationID, true, "", nil)
	var operation operationRecord
	if err != nil || status != http.StatusOK || json.Unmarshal(response, &operation) != nil ||
		operation.ID != operationID || string(operation.Status) != "succeeded" ||
		operation.ProjectID != fixture.projectID || operation.RepositoryID != fixture.repositoryID {
		t.Fatal("restarted API did not return the original successful operation")
	}
	status, headers, response, err := engine.api.request(ctx, http.MethodPost, path+"/operations", true, "fixture-build", buildBody)
	var replay operationRecord
	if err != nil || status != http.StatusOK || headers.Get("Idempotency-Replayed") != "true" ||
		json.Unmarshal(response, &replay) != nil || replay.ID != operationID {
		t.Fatal("restarted API failed to replay the original operation")
	}
	status, _, response, err = engine.api.request(ctx, http.MethodGet, path+"/artifacts", true, "", nil)
	var artifacts artifactListResult
	if err != nil || status != http.StatusOK || json.Unmarshal(response, &artifacts) != nil ||
		len(artifacts.Items) != 1 || artifacts.NextCursor != nil ||
		artifacts.Items[0].ID != artifact.ID || artifacts.Items[0].ContentDigest != artifact.ContentDigest ||
		artifacts.Items[0].BuildOperationID != operationID {
		t.Fatal("restarted API did not return the same verified artifact")
	}
	if err := fixture.pool.QueryRow(ctx, `SELECT count(*) FROM operations WHERE project_id=$1::uuid AND repository_id=$2::uuid`, fixture.projectID, fixture.repositoryID).Scan(&operationCount); err != nil || operationCount != 1 {
		t.Fatal("API restart or replay created a duplicate operation")
	}
	assertOtherProcesses()
	t.Log("verified real API process restart, durable build and artifact identity, authentication and idempotent replay")
}

func engineTestPodmanCommand(ctx context.Context, podman string, env []string, args ...string) (string, int, error) {
	commandCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(commandCtx, podman, args...)
	cmd.Env = env
	output := operationWorkerDeployPodmanLimitedOutput{limit: operationWorkerDeployPodmanOutputLimit}
	cmd.Stdout = &output
	cmd.Stderr = io.Discard
	err := cmd.Run()
	if commandCtx.Err() != nil {
		return "", -1, commandCtx.Err()
	}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return "", exitErr.ExitCode(), nil
		}
		return "", -1, err
	}
	return strings.TrimSpace(string(output.data)), 0, nil
}

func isolatedEnginePodmanEnvironment(t *testing.T, podman string) []string {
	t.Helper()
	// Podman/conmon create Unix-domain sockets below this directory.
	// Go's test-name-derived temporary directory can consume most of Linux's
	// sockaddr_un path budget, so use a short random root instead.
	root, err := os.MkdirTemp("", "nxp-")
	if err != nil {
		t.Fatal("could not create private Podman root")
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Error("could not remove isolated Podman root")
		}
	})
	for _, name := range []string{"home", "data", "config", "runtime", "graph", "run"} {
		if err := os.Mkdir(filepath.Join(root, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	graph := filepath.Join(root, "graph")
	run := filepath.Join(root, "run")
	conf := filepath.Join(root, "storage.conf")
	// A scratch image is sufficient for acceptance. VFS avoids depending on
	// the user's overlay configuration or sharing the host's image store.
	content := fmt.Sprintf("[storage]\ndriver = %q\ngraphroot = %q\nrunroot = %q\nrootless_storage_path = %q\n", "vfs", graph, run, graph)
	if err := os.WriteFile(conf, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	env := append(engineTestBaseEnv(filepath.Join(root, "home")),
		"XDG_DATA_HOME="+filepath.Join(root, "data"),
		"XDG_CONFIG_HOME="+filepath.Join(root, "config"),
		"XDG_RUNTIME_DIR="+filepath.Join(root, "runtime"),
		"CONTAINERS_STORAGE_CONF="+conf,
	)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	mode, code, err := engineTestPodmanCommand(ctx, podman, env, "info", "--format", "{{.Host.Security.Rootless}}")
	if err != nil || code != 0 || mode != "true" {
		t.Fatal("isolated Podman is not confirmed rootless")
	}
	// Podman versions can normalize rootless storage paths or place
	// transient state below XDG_RUNTIME_DIR. Verify the actual resolved
	// storage paths instead of requiring a particular textual spelling.
	info, code, err := engineTestPodmanCommand(ctx, podman, env, "info", "--format", "{{json .Store}}")
	var store struct {
		GraphRoot       string `json:"graphRoot"`
		RunRoot         string `json:"runRoot"`
		GraphDriverName string `json:"graphDriverName"`
	}
	if err != nil || code != 0 || json.Unmarshal([]byte(info), &store) != nil {
		t.Fatalf("could not inspect isolated Podman storage (exit %d)", code)
	}
	if store.GraphDriverName != "vfs" ||
		!engineTestPrivateStoragePath(root, store.GraphRoot) ||
		!engineTestPrivateStoragePath(root, store.RunRoot) ||
		store.GraphRoot == store.RunRoot {
		t.Fatalf("Podman did not select isolated VFS storage; graphroot=%q runroot=%q driver=%q; refusing deployment", store.GraphRoot, store.RunRoot, store.GraphDriverName)
	}
	return env
}

func engineTestPrivateStoragePath(root, candidate string) bool {
	if !filepath.IsAbs(root) || !filepath.IsAbs(candidate) {
		return false
	}
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return false
	}
	resolvedPath, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return false
	}
	relative, err := filepath.Rel(resolvedRoot, resolvedPath)
	return err == nil && relative != "." && relative != ".." &&
		!strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func TestEngineTestPrivateStoragePath(t *testing.T) {
	root := t.TempDir()
	inside := filepath.Join(root, "graph")
	outside := t.TempDir()
	if err := os.Mkdir(inside, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "escape")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path string
		want bool
	}{
		{inside, true},
		{root, false},
		{outside, false},
		{link, false},
		{"relative", false},
		{filepath.Join(root, "missing"), false},
	} {
		if got := engineTestPrivateStoragePath(root, tc.path); got != tc.want {
			t.Errorf("private storage path %q: got %t, want %t", tc.path, got, tc.want)
		}
	}
}

// Do not print external command output or arbitrary stored error summaries.
// Report only known, fixed production failure codes for fixture diagnostics.
func engineTestDeploymentFailureKind(code *string) string {
	if code == nil {
		return "none"
	}
	switch *code {
	case "invalid_deploy_context", "deploy_executor_not_configured",
		"invalid_deploy_task", "deployment_runtime_not_configured",
		"deployment_artifact_unavailable", "deployment_artifact_integrity_failed",
		"deployment_artifact_lookup_failed", "deployment_preflight_interrupted",
		"deployment_artifact_file_unavailable", "deployment_artifact_file_integrity_failed",
		"deployment_artifact_file_check_failed", "deployment_record_conflict",
		"deployment_record_unavailable", "deployment_outcome_unknown",
		"deployment_runtime_failed", "deployment_runtime_reference_unknown",
		"deployment_result_persistence_unknown", "deployment_upstream_address_invalid",
		"deployment_readiness_unverified", "lease_renewal_failed",
		"task_load_failed", "task_integrity_failure":
		return *code
	default:
		return "unclassified"
	}
}

func verifyEngineArtifactDeployment(t *testing.T, fixture *operationStoreTestFixture, engine engineTestOrchestrator, buildkit *engineTestProcess, podman string, env []string, artifact artifactListItem) (string, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	image, err := operationWorkerBuildImageReference(artifact.BuildOperationID)
	if err != nil || image != artifact.ImageReference {
		t.Fatal("build artifact does not have its expected operation-scoped image reference")
	}
	// Register cleanup before dispatch, including when the API response is
	// lost after durable creation. Only this fixture's recorded deployment
	// identities and this build's verified image reference may be removed.
	t.Cleanup(func() {
		engine.worker.stop(t)
		engine.ingress.stop(t)
		engine.control.stop(t)
		cleanupCtx, cancelCleanup := context.WithTimeout(context.Background(), time.Minute)
		defer cancelCleanup()
		rows, err := fixture.pool.Query(cleanupCtx, `SELECT id::text, last_operation_id::text FROM deployments WHERE project_id=$1::uuid AND repository_id=$2::uuid AND artifact_id=$3::uuid`, fixture.projectID, fixture.repositoryID, artifact.ID)
		if err != nil {
			t.Error("could not discover fixture-owned deployment resources for cleanup")
			return
		}
		for rows.Next() {
			var id, operationID string
			if err := rows.Scan(&id, &operationID); err != nil {
				t.Error("could not read fixture deployment identity for cleanup")
				continue
			}
			name := operationWorkerDeployPodmanContainerName(id)
			_, code, err := engineTestPodmanCommand(cleanupCtx, podman, env, "container", "exists", name)
			if err == nil && code == 1 {
				continue
			}
			if err != nil || code != 0 {
				t.Error("could not verify fixture-owned Podman container existence")
				continue
			}
			// Confirm ownership rather than removing a conflicting object.
			raw, code, err := engineTestPodmanCommand(cleanupCtx, podman, env, "container", "inspect", name)
			var entries []operationWorkerDeployPodmanContainer
			if err != nil || code != 0 || json.Unmarshal([]byte(raw), &entries) != nil || len(entries) != 1 ||
				entries[0].Config.Labels[operationWorkerDeployPodmanOperationLabel] != operationID ||
				entries[0].Config.Labels[operationWorkerDeployPodmanDeploymentLabel] != id {
				t.Error("refusing cleanup without both fixture ownership labels")
				continue
			}
			if decoded, err := hex.DecodeString(entries[0].ID); err != nil || len(decoded) != 32 {
				t.Error("refusing cleanup without a full container ID")
				continue
			}
			if _, code, err := engineTestPodmanCommand(cleanupCtx, podman, env, "container", "rm", "--force", entries[0].ID); err != nil || code != 0 {
				t.Error("could not remove fixture-owned deployment container")
			}
		}
		if rows.Err() != nil {
			t.Error("could not enumerate all fixture-owned deployments")
		}
		rows.Close()
		_, code, err := engineTestPodmanCommand(cleanupCtx, podman, env, "image", "exists", image)
		if err != nil || code != 0 && code != 1 {
			t.Error("could not establish fixture image existence during cleanup")
		} else if code == 0 {
			if _, code, err := engineTestPodmanCommand(cleanupCtx, podman, env, "image", "rm", image); err != nil || code != 0 {
				t.Error("could not remove fixture-owned image")
			}
		}
		remaining, code, err := engineTestPodmanCommand(cleanupCtx, podman, env, "ps", "--all", "--quiet")
		if err != nil || code != 0 || remaining != "" {
			t.Error("isolated Podman store did not return to zero containers")
		}
		// Ingress may have discovered a route during the deployment test.
		// Remove only this project's routes before its fixture FK cleanup.
		if _, err := fixture.pool.Exec(cleanupCtx, "DELETE FROM deployment_routes WHERE project_id=$1::uuid", fixture.projectID); err != nil {
			t.Error("could not remove fixture-owned deployment routes")
		}
	})

	path := "/v1/projects/" + fixture.projectID + "/repositories/" + fixture.repositoryID + "/operations"
	body, err := json.Marshal(map[string]any{"operationType": "deploy", "artifactId": artifact.ID, "applicationPort": controlledGitFixturePort})
	if err != nil {
		t.Fatal(err)
	}
	status, _, _, err := engine.api.request(ctx, http.MethodPost, path, false, "fixture-deploy", body)
	if err != nil || status != http.StatusUnauthorized {
		t.Fatalf("unauthorized deployment submission: status %d, error %v", status, err)
	}
	status, headers, response, err := engine.api.request(ctx, http.MethodPost, path, true, "fixture-deploy", body)
	var operation operationRecord
	if err != nil || status != http.StatusAccepted || headers.Get("Idempotency-Replayed") != "false" ||
		json.Unmarshal(response, &operation) != nil || operation.ID == "" ||
		operation.ProjectID != fixture.projectID || operation.RepositoryID != fixture.repositoryID ||
		operation.OperationType != operationTypeDeploy {
		t.Fatalf("authenticated deployment was not durably accepted: status %d, error %v", status, err)
	}
	status, headers, response, err = engine.api.request(ctx, http.MethodPost, path, true, "fixture-deploy", body)
	var replay operationRecord
	if err != nil || status != http.StatusOK || headers.Get("Idempotency-Replayed") != "true" ||
		json.Unmarshal(response, &replay) != nil || replay.ID != operation.ID {
		t.Fatal("deployment idempotency replay did not return the same operation")
	}
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	lastProgress := ""
	for {
		for _, process := range []*engineTestProcess{engine.control, engine.worker, engine.ingress, buildkit} {
			process.assertAlive(t)
		}
		status, _, response, err = engine.api.request(ctx, http.MethodGet, "/v1/operations/"+operation.ID, true, "", nil)
		var observed operationRecord
		if err != nil || status != http.StatusOK || json.Unmarshal(response, &observed) != nil || observed.ID != operation.ID {
			t.Fatalf("inspect deploy operation: status %d, error %v", status, err)
		}
		failureKind := engineTestDeploymentFailureKind(observed.ErrorCode)
		progress := fmt.Sprintf("state=%s attempt=%d failure=%s", observed.Status, observed.AttemptCount, failureKind)
		if progress != lastProgress {
			t.Logf("deployment progress: %s", progress)
			lastProgress = progress
		}
		if string(observed.Status) == "succeeded" {
			break
		}
		switch string(observed.Status) {
		case "failed", "needs_reconciliation", "cancelled":
			t.Fatalf("deployment reached unsuccessful state %q (attempt %d, failure %s; Podman diagnostic: %s)", observed.Status, observed.AttemptCount, failureKind, engine.worker.output.podmanFailureDiagnostic())
		}
		select {
		case <-ctx.Done():
			t.Fatalf("deployment did not complete; last observed state %q (attempt %d, failure %s; Podman diagnostic: %s)", observed.Status, observed.AttemptCount, failureKind, engine.worker.output.podmanFailureDiagnostic())
		case <-ticker.C:
		}
	}
	var count int
	var deploymentID, upstream, containerID string
	if err := fixture.pool.QueryRow(ctx, `SELECT count(*) FROM deployments WHERE project_id=$1::uuid AND repository_id=$2::uuid`, fixture.projectID, fixture.repositoryID).Scan(&count); err != nil || count != 1 {
		t.Fatal("expected exactly one durable deployment for the fixture")
	}
	if err := fixture.pool.QueryRow(ctx, `SELECT id::text, upstream_address, runtime_instance_ref FROM deployments WHERE project_id=$1::uuid AND repository_id=$2::uuid AND artifact_id=$3::uuid AND last_operation_id=$4::uuid AND desired_state='active' AND observed_state='ready'`, fixture.projectID, fixture.repositoryID, artifact.ID, operation.ID).Scan(&deploymentID, &upstream, &containerID); err != nil {
		t.Fatal("durable ready deployment does not match the accepted artifact and operation")
	}
	host, port, err := net.SplitHostPort(upstream)
	portNumber, portErr := strconv.Atoi(port)
	if err != nil || host != "127.0.0.1" || portErr != nil || portNumber < 1 || portNumber > 65535 {
		t.Fatal("persisted upstream is not a canonical loopback binding")
	}
	name := operationWorkerDeployPodmanContainerName(deploymentID)
	raw, code, err := engineTestPodmanCommand(ctx, podman, env, "container", "inspect", name)
	var containers []struct {
		ID    string `json:"Id"`
		Image string `json:"Image"`
		State struct {
			Running bool `json:"Running"`
		} `json:"State"`
		Config struct {
			Labels map[string]string `json:"Labels"`
			Env    []string          `json:"Env"`
		} `json:"Config"`
		HostConfig *struct {
			Privileged  bool     `json:"Privileged"`
			NetworkMode string   `json:"NetworkMode"`
			SecurityOpt []string `json:"SecurityOpt"`
		} `json:"HostConfig"`
		Mounts []struct {
			Type string `json:"Type"`
		} `json:"Mounts"`
	}
	if err != nil || code != 0 || json.Unmarshal([]byte(raw), &containers) != nil || len(containers) != 1 {
		t.Fatal("could not independently inspect deployed container")
	}
	instance := containers[0]
	if instance.HostConfig == nil || instance.HostConfig.Privileged ||
		!strings.HasPrefix(instance.HostConfig.NetworkMode, "slirp4netns") ||
		!slices.Contains(instance.HostConfig.SecurityOpt, "no-new-privileges") {
		t.Fatal("unexpected runtime network or privilege configuration")
	}
	for _, mount := range instance.Mounts {
		if mount.Type != "tmpfs" {
			t.Fatal("unexpected persistent or host mount in scratch application")
		}
	}
	for _, entry := range instance.Config.Env {
		key, _, _ := strings.Cut(entry, "=")
		if key == "DATABASE_URL" || key == "TEST_DATABASE_URL" || strings.HasPrefix(key, "NEXVARIN_") {
			t.Fatal("engine configuration leaked into application environment")
		}
	}
	labels := instance.Config.Labels
	if instance.ID != containerID || !instance.State.Running ||
		labels[operationWorkerDeployPodmanOperationLabel] != operation.ID ||
		labels[operationWorkerDeployPodmanDeploymentLabel] != deploymentID ||
		labels[operationWorkerDeployPodmanDigestLabel] != artifact.ContentDigest ||
		labels[operationWorkerDeployPodmanImageLabel] != image ||
		labels[operationWorkerDeployPodmanApplicationPortLabel] != strconv.Itoa(controlledGitFixturePort) {
		t.Fatal("running container identity or provenance does not match the durable deployment")
	}
	imageID, code, err := engineTestPodmanCommand(ctx, podman, env, "image", "inspect", "--format", "{{.Id}}", image)
	if err != nil || code != 0 || strings.TrimPrefix(imageID, "sha256:") != strings.TrimPrefix(instance.Image, "sha256:") {
		t.Fatal("running container image is not the loaded build image")
	}
	mapping, code, err := engineTestPodmanCommand(ctx, podman, env, "port", name)
	if err != nil || code != 0 || mapping != strconv.Itoa(controlledGitFixturePort)+"/tcp -> "+upstream {
		t.Fatal("actual Podman published ports do not match the exclusive loopback upstream")
	}
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport: transport,
		Timeout:   2 * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+upstream+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	reply, err := client.Do(request)
	if err != nil {
		t.Fatal("fixture application did not answer on verified loopback upstream")
	}
	defer reply.Body.Close()
	content, err := io.ReadAll(io.LimitReader(reply.Body, 1024))
	if err != nil || reply.StatusCode != http.StatusOK || string(content) != controlledGitFixtureResponse {
		t.Fatal("running application did not return the expected source fixture response")
	}
	t.Log("verified exact BuildKit artifact deployment and rootless loopback application response")
	return deploymentID, upstream
}

func verifyEnginePreviewRoute(t *testing.T, fixture *operationStoreTestFixture, engine engineTestOrchestrator, buildkit *engineTestProcess, deploymentID, upstream string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), deploymentRouteReconcileLeaseDuration+45*time.Second)
	defer cancel()
	hostname := "d-" + strings.ReplaceAll(deploymentID, "-", "") + ".preview.example.test"
	var routeID, routeHostname, desired, observed, previewAddress, lastError string
	var desiredGeneration, observedGeneration int64
	var reconciled bool
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		for _, process := range []*engineTestProcess{engine.control, engine.worker, engine.ingress, buildkit} {
			process.assertAlive(t)
		}
		select {
		case <-engine.caddy.process.done:
			t.Fatal("Caddy exited before preview route convergence")
		default:
		}
		// No route records are inserted by the harness. Observe the actual
		// ingress process discovering the ready deployment and projecting
		// its preview hostname only after active Caddy reconciliation.
		err := fixture.pool.QueryRow(ctx, `
			SELECT COALESCE(r.id::text, ''), COALESCE(r.hostname, ''),
			       COALESCE(r.desired_state, ''), COALESCE(r.observed_state, ''),
			       COALESCE(r.desired_generation, 0), COALESCE(r.observed_generation, 0),
			       COALESCE(d.preview_address, ''), COALESCE(r.last_error_code, ''),
			       r.last_reconciled_at IS NOT NULL
			FROM deployments d
			LEFT JOIN deployment_routes r ON r.deployment_id=d.id
			    AND r.project_id=d.project_id AND r.repository_id=d.repository_id
			WHERE d.id=$1::uuid AND d.project_id=$2::uuid AND d.repository_id=$3::uuid
			    AND d.upstream_address=$4 AND d.observed_state='ready'
			    AND d.desired_state='active'
		`, deploymentID, fixture.projectID, fixture.repositoryID, upstream).Scan(
			&routeID, &routeHostname, &desired, &observed, &desiredGeneration,
			&observedGeneration, &previewAddress, &lastError, &reconciled,
		)
		if err != nil {
			t.Fatalf("could not observe the durable ready deployment and route: %v", err)
		}
		if routeID != "" && (routeHostname != hostname || desired != "active" || desiredGeneration < 1) {
			t.Fatal("ingress discovered a route with unexpected hostname or desired state")
		}
		if observed == "active" && observedGeneration == desiredGeneration && desiredGeneration > 0 &&
			previewAddress == hostname && reconciled && lastError == "" {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("preview route did not converge: desired=%q observed=%q generations=%d/%d error_code=%q", desired, observed, desiredGeneration, observedGeneration, lastError)
		case <-ticker.C:
		}
	}
	var count int
	if err := fixture.pool.QueryRow(ctx, "SELECT count(*) FROM deployment_routes WHERE project_id=$1::uuid AND repository_id=$2::uuid", fixture.projectID, fixture.repositoryID).Scan(&count); err != nil || count != 1 {
		t.Fatal("expected exactly one discovered fixture route")
	}

	// Independently read the actual live Caddy configuration and verify
	// the route ID, exact host matcher and upstream, not just the DB state.
	routes, _ := engine.caddy.readServerRoutes(t)
	namespace := caddyAdminIntegrationNamespaceRoutes(t, routes)
	if len(namespace) != 1 || len(routes) != 2 {
		t.Fatal("Caddy route inventory does not contain exactly the fixture route and operator configuration")
	}
	raw, err := json.Marshal(namespace[0])
	if err != nil {
		t.Fatal(err)
	}
	var installed caddyRouteJSON
	if json.Unmarshal(raw, &installed) != nil || installed.ID != "nexvarin-route-"+routeID ||
		len(installed.Match) != 1 || len(installed.Match[0].Host) != 1 || installed.Match[0].Host[0] != hostname ||
		len(installed.Handle) != 1 || installed.Handle[0].Handler != "reverse_proxy" ||
		len(installed.Handle[0].Upstreams) != 1 || installed.Handle[0].Upstreams[0].Dial != upstream {
		t.Fatal("live Caddy route does not match the durable route and verified Podman upstream")
	}
	operatorPresent := false
	for _, route := range routes {
		if route["@id"] == caddyAdminIntegrationOperatorRouteID {
			operatorPresent = true
		}
	}
	if !operatorPresent {
		t.Fatal("operator-owned Caddy route was modified or removed")
	}

	// Send the request to Caddy's distinct loopback listener. Set the Host
	// header explicitly so the request cannot bypass Caddy through DNS.
	address := engine.caddy.listenAddress
	host, port, err := net.SplitHostPort(address)
	number, portErr := strconv.Atoi(port)
	if err != nil || portErr != nil || host != "127.0.0.1" || number < 1 || number > 65535 || address == upstream {
		t.Fatal("Caddy listener is not a distinct loopback endpoint")
	}
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport: transport,
		Timeout:   2 * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	probe := func(requestHost string) (int, string) {
		t.Helper()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+address+"/", nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Host = requestHost
		reply, err := client.Do(request)
		if err != nil {
			t.Fatalf("Caddy HTTP request for %q failed: %v", requestHost, err)
		}
		defer reply.Body.Close()
		content, err := io.ReadAll(io.LimitReader(reply.Body, 1024))
		if err != nil {
			t.Fatal("could not read Caddy HTTP response")
		}
		return reply.StatusCode, string(content)
	}
	if status, body := probe(hostname); status != http.StatusOK || body != controlledGitFixtureResponse {
		t.Fatalf("Caddy preview did not return the fixture response (HTTP %d)", status)
	}
	if _, body := probe("unregistered.preview.example.test"); body == controlledGitFixtureResponse {
		t.Fatal("unregistered preview hostname reached the fixture application")
	}
	if status, body := probe("operator.preview.example.test"); status != http.StatusOK || body != "operator-owned" {
		t.Fatalf("operator-owned route no longer serves its original response (HTTP %d)", status)
	}
	t.Log("verified discovered preview route, live Caddy reverse proxy and hostname isolation")
	return routeID
}

// restartEngineTestProcess verifies a graceful process restart, not crash recovery.
func restartEngineTestProcess(t *testing.T, process **engineTestProcess, binary string, environment []string, startupMessage string) {
	t.Helper()
	original := *process
	original.stop(t)
	select {
	case <-original.done:
		if original.waitErr != nil {
			t.Fatal("process failed to exit cleanly before restart")
		}
	default:
		t.Fatal("original process remains active")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	*process = startEngineTestProcess(t, original.name, binary, environment)
	(*process).waitForStartup(t, ctx, startupMessage)
	t.Logf("verified graceful %s process restart", original.name)
}
