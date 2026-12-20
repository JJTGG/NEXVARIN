package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/cgi"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const (
	controlledGitFixtureHost     = "nexvarin-fixture.test"
	controlledGitFixtureURL      = "https://nexvarin-fixture.test/fixture.git"
	controlledGitFixtureResponse = "nexvarin-controlled-fixture-v1\n"
	controlledGitFixturePort     = 8080
)

// controlledGitFixture is only test infrastructure. The repository is
// immutable after startup; no client can push or select another repository.
type controlledGitFixture struct {
	caPath   string
	revision string
}

func controlledGitFixtureCommand(t *testing.T, ctx context.Context, dir string, env []string, executable string, args ...string) string {
	t.Helper()
	command := exec.CommandContext(ctx, executable, args...)
	command.Dir = dir
	command.Env = env
	output, err := command.CombinedOutput()
	if err != nil {
		if len(output) > 4096 {
			output = output[len(output)-4096:]
		}
		t.Fatalf("fixture command %s failed: %v\n%s", filepath.Base(executable), err, output)
	}
	return strings.TrimSpace(string(output))
}

func controlledGitFixtureTLS(t *testing.T, root string) (string, tls.Certificate, *x509.CertPool) {
	t.Helper()
	now := time.Now()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "NEXVARIN fixture CA"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(time.Hour),
		BasicConstraintsValid: true,
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	parsedCA, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	serverKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: controlledGitFixtureHost},
		DNSNames:     []string{controlledGitFixtureHost},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, parsedCA, &serverKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caPath := filepath.Join(root, "fixture-ca.pem")
	if err := os.WriteFile(caPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(parsedCA)
	return caPath, tls.Certificate{
		Certificate: [][]byte{leafDER, caDER},
		PrivateKey:  serverKey,
	}, pool
}

// controlledGitFixtureHandler invokes Git's standard smart HTTP CGI backend
// only for the two read-only upload-pack operations on the fixed repository.
func controlledGitFixtureHandler(gitPath string, root string) http.Handler {
	backend := &cgi.Handler{
		Path: gitPath,
		Args: []string{"http-backend"},
		Dir:  root,
		Env: []string{
			"GIT_PROJECT_ROOT=" + root,
			"GIT_HTTP_EXPORT_ALL=1",
			"GIT_CONFIG_NOSYSTEM=1",
			"GIT_CONFIG_GLOBAL=" + os.DevNull,
			"GIT_TERMINAL_PROMPT=0",
			"HOME=" + root,
			"LC_ALL=C",
		},
		Stderr: io.Discard,
		Logger: log.New(io.Discard, "", 0),
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != controlledGitFixtureHost && r.Host != controlledGitFixtureHost+":443" {
			http.Error(w, "unexpected host", http.StatusBadRequest)
			return
		}
		if r.URL.EscapedPath() != r.URL.Path {
			http.NotFound(w, r)
			return
		}
		switch {
		case r.Method == http.MethodGet &&
			r.URL.Path == "/fixture.git/info/refs" &&
			r.URL.RawQuery == "service=git-upload-pack":
		case r.Method == http.MethodPost &&
			r.URL.Path == "/fixture.git/git-upload-pack" &&
			r.URL.RawQuery == "" &&
			r.Header.Get("Content-Type") == "application/x-git-upload-pack-request":
			if r.ContentLength < 0 || r.ContentLength > 1<<20 {
				http.Error(w, "invalid request size", http.StatusRequestEntityTooLarge)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		default:
			http.NotFound(w, r)
			return
		}
		backend.ServeHTTP(w, r)
	})
}

func startControlledGitFixture(t *testing.T) controlledGitFixture {
	t.Helper()
	if os.Getenv("NEXVARIN_HTTPS_GIT_INTEGRATION") != "1" {
		t.Skip("requires isolated Linux fixture hostname and port 443")
	}
	if runtime.GOOS != "linux" || os.Geteuid() == 0 {
		t.Fatal("controlled HTTPS Git integration requires a non-root Linux process")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	addresses, err := net.DefaultResolver.LookupIPAddr(ctx, controlledGitFixtureHost)
	if err != nil || len(addresses) == 0 {
		t.Fatalf("fixture hostname must resolve exclusively to 127.0.0.1: %v", err)
	}
	for _, address := range addresses {
		if !address.IP.Equal(net.IPv4(127, 0, 0, 1)) {
			t.Fatalf("fixture hostname resolved outside its loopback boundary: %s", address.IP)
		}
	}

	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	gitPath, err = filepath.Abs(gitPath)
	if err != nil {
		t.Fatal(err)
	}
	goPath, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	source := filepath.Join(root, "source")
	if err := os.Mkdir(source, 0o700); err != nil {
		t.Fatal(err)
	}
	appSource := fmt.Sprintf("package main\nimport (\"fmt\"; \"net/http\")\nfunc main() { http.HandleFunc(\"/health\", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, %q) }); http.HandleFunc(\"/\", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, %q) }); if err := http.ListenAndServe(\":%d\", nil); err != nil { panic(err) } }\n", controlledGitFixtureResponse, controlledGitFixtureResponse, controlledGitFixturePort)
	files := map[string]string{
		"main.go":      appSource,
		"Dockerfile":   "FROM scratch\nCOPY app /app\nEXPOSE 8080\nENTRYPOINT [\"/app\"]\n",
		"response.txt": controlledGitFixtureResponse,
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(source, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	buildEnv := append(os.Environ(),
		"CGO_ENABLED=0", "GOOS=linux", "GOARCH="+runtime.GOARCH,
		"GO111MODULE=off", "GOWORK=off", "GOTOOLCHAIN=local", "GOPROXY=off",
		"GOSUMDB=off", "GOFLAGS=",
	)
	controlledGitFixtureCommand(t, ctx, source, buildEnv, goPath, "build", "-trimpath", "-o", "app", "main.go")
	gitEnv := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + root,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_TERMINAL_PROMPT=0",
		"LC_ALL=C",
	}
	controlledGitFixtureCommand(t, ctx, source, gitEnv, gitPath, "init", "--quiet", "--initial-branch=main")
	controlledGitFixtureCommand(t, ctx, source, gitEnv, gitPath, "add", "--", "main.go", "Dockerfile", "response.txt", "app")
	controlledGitFixtureCommand(t, ctx, source, gitEnv, gitPath, "-c", "user.name=NEXVARIN Fixture", "-c", "user.email=fixture@example.test", "-c", "commit.gpgsign=false", "commit", "--quiet", "-m", "Controlled test application")
	revision := controlledGitFixtureCommand(t, ctx, source, gitEnv, gitPath, "rev-parse", "HEAD")
	if !isValidGitRevision(revision) {
		t.Fatal("fixture commit identifier is invalid")
	}
	repository := filepath.Join(root, "fixture.git")
	controlledGitFixtureCommand(t, ctx, root, gitEnv, gitPath, "clone", "--quiet", "--bare", source, repository)
	controlledGitFixtureCommand(t, ctx, repository, gitEnv, gitPath, "config", "http.receivepack", "false")

	caPath, certificate, pool := controlledGitFixtureTLS(t, root)
	listener, err := net.Listen("tcp4", "127.0.0.1:443")
	if err != nil {
		t.Fatalf("bind isolated HTTPS fixture: %v", err)
	}
	server := &http.Server{
		Handler:           controlledGitFixtureHandler(gitPath, root),
		TLSConfig:         &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12},
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       10 * time.Second,
		MaxHeaderBytes:    16 << 10,
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	done := make(chan error, 1)
	go func() { done <- server.ServeTLS(listener, "", "") }()
	t.Cleanup(func() {
		if err := server.Close(); err != nil {
			t.Errorf("close HTTPS Git fixture: %v", err)
		}
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("HTTPS Git fixture stopped unexpectedly: %v", err)
		}
	})

	// The listener is already bound; a real authenticated TLS request proves
	// readiness and the Git upload-pack advertisement before checkout.
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	for _, check := range []struct {
		path   string
		status int
	}{
		{"/fixture.git/info/refs?service=git-upload-pack", http.StatusOK},
		{"/fixture.git/info/refs?service=git-receive-pack", http.StatusNotFound},
		{"/other.git/info/refs?service=git-upload-pack", http.StatusNotFound},
		{"/fixture.git/HEAD", http.StatusNotFound},
	} {
		response, err := client.Get("https://" + controlledGitFixtureHost + check.path)
		if err != nil {
			t.Fatalf("verify fixture HTTPS boundary: %v", err)
		}
		response.Body.Close()
		if response.StatusCode != check.status {
			t.Fatalf("fixture request %s: status %d, want %d", check.path, response.StatusCode, check.status)
		}
	}
	return controlledGitFixture{caPath: caPath, revision: revision}
}

func TestControlledHTTPSGitFixture(t *testing.T) {
	fixture := startControlledGitFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	source := operationWorkerSource{Provider: "generic_git", CanonicalURL: controlledGitFixtureURL}
	if checkout, err := checkoutOperationWorkerSource(ctx, source, fixture.revision); err == nil {
		_ = checkout.Cleanup()
		t.Fatal("the untrusted fixture CA was accepted")
	}
	ca, err := loadOperationWorkerGitCA(fixture.caPath)
	if err != nil {
		t.Fatal(err)
	}
	checkout, err := checkoutOperationWorkerSourceWithCA(ctx, source, fixture.revision, ca)
	if err != nil {
		t.Fatalf("real HTTPS checkout with verified CA: %v", err)
	}
	defer func() {
		if err := checkout.Cleanup(); err != nil {
			t.Error(err)
		}
	}()
	if checkout.Revision() != fixture.revision {
		t.Fatal("checked-out revision differs from immutable fixture commit")
	}
	content, err := os.ReadFile(filepath.Join(checkout.Directory(), "response.txt"))
	if err != nil || string(content) != controlledGitFixtureResponse {
		t.Fatalf("unexpected checked-out application response: %v", err)
	}
	info, err := os.Stat(filepath.Join(checkout.Directory(), "app"))
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		t.Fatal("fixture application binary is missing or is not executable")
	}
}
