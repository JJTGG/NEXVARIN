package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const connectorOrigin = "http://nexvarin-connector.invalid"
const connectorHost = "nexvarin-connector.invalid"

// The prototype is a host-owned, single-scope capability. This is NOT a
// deployment grant, and the Engine never mounts it into an ordinary workload.
type connectorConfig struct {
	socket  string
	engine  config
	expires time.Time
}

func loadConnectorConfig(now time.Time) (connectorConfig, error) {
	var c connectorConfig
	if os.Getenv("NEXVARIN_CONNECTOR_PROTOTYPE") != "1" {
		return c, errors.New("explicit host connector prototype opt-in required")
	}
	c.socket = os.Getenv("NEXVARIN_CONNECTOR_SOCKET")
	if !validSocketPath(c.socket) {
		return c, errors.New("absolute connector socket path required")
	}
	addr := os.Getenv("NEXVARIN_CONNECTOR_ENGINE_ADDR")
	if !loopbackAddress(addr) {
		return c, errors.New("literal loopback Engine address required")
	}
	c.engine.engineOrigin = "http://" + addr
	c.engine.scope = Scope{ProjectID: os.Getenv("NEXVARIN_CONNECTOR_PROJECT_ID"), RepositoryID: os.Getenv("NEXVARIN_CONNECTOR_REPOSITORY_ID")}
	if !uuidPattern.MatchString(c.engine.scope.ProjectID) || !uuidPattern.MatchString(c.engine.scope.RepositoryID) {
		return c, errors.New("canonical connector scope required")
	}
	var err error
	c.expires, err = time.Parse(time.RFC3339, os.Getenv("NEXVARIN_CONNECTOR_EXPIRES_AT"))
	if err != nil || !c.expires.After(now) || c.expires.After(now.Add(24*time.Hour)) {
		return c, errors.New("connector expiry must be within the next 24 hours")
	}
	c.engine.engineToken, err = readPrivateFile(os.Getenv("NEXVARIN_CONNECTOR_ENGINE_TOKEN_FILE"), 4096)
	if err != nil || len(c.engine.engineToken) < 32 || !bearerPattern.MatchString(c.engine.engineToken) {
		return c, errors.New("protected host Engine token file required")
	}
	return c, nil
}

// Existing names (including stale sockets) are refused, not deleted or replaced.
// The parent is private and owned by the service account. That account and host
// administrators are trusted. No child is reachable by other Unix users.
func listenConnector(socket string) (*net.UnixListener, error) {
	if !validSocketPath(socket) {
		return nil, errors.New("invalid socket path")
	}
	parent := filepath.Dir(socket)
	real, err := filepath.EvalSymlinks(parent)
	if err != nil || real != parent {
		return nil, errors.New("connector directory must be canonical")
	}
	info, err := os.Lstat(parent)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return nil, errors.New("connector directory must be private (0700)")
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Uid != uint32(os.Geteuid()) {
		return nil, errors.New("connector directory must be owned by the service user")
	}
	// Parent ancestors must not allow untrusted renames. Sticky shared temp dirs
	// are permitted for the host-only test prototype.
	for p := filepath.Dir(parent); ; p = filepath.Dir(p) {
		i, e := os.Lstat(p)
		if e != nil || !i.IsDir() {
			return nil, errors.New("invalid connector ancestor")
		}
		s, ok := i.Sys().(*syscall.Stat_t)
		if !ok || (s.Uid != 0 && s.Uid != uint32(os.Geteuid())) || ((i.Mode().Perm()&0022) != 0 && i.Mode()&os.ModeSticky == 0) {
			return nil, errors.New("untrusted connector ancestor")
		}
		if p == "/" {
			break
		}
	}
	if _, err = os.Lstat(socket); !os.IsNotExist(err) {
		return nil, errors.New("connector socket path already exists or cannot be inspected")
	}
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		return nil, errors.New("cannot bind connector socket")
	}
	l.SetUnlinkOnClose(true)
	if err = os.Chmod(socket, 0600); err != nil {
		l.Close()
		return nil, errors.New("cannot restrict connector socket")
	}
	return l, nil
}

func connectorHandler(e *Engine, lifetime context.Context) http.Handler {
	// Only reuse typed resource methods, not the browser router or a generic proxy.
	a := &app{engine: e}
	m := http.NewServeMux()
	prefix := e.repositoryPath()
	m.HandleFunc("GET /health/live", func(w http.ResponseWriter, r *http.Request) {
		v := e.observation(r.Context(), "/health/live")
		if v.State != "ok" {
			problem(w, 503, "engine_unavailable", "Engine observation unavailable")
			return
		}
		writeJSON(w, 200, map[string]string{"status": "ok"})
	})
	m.HandleFunc("GET /health/ready", func(w http.ResponseWriter, r *http.Request) {
		v := e.observation(r.Context(), "/health/ready")
		if v.State == "ok" {
			writeJSON(w, 200, map[string]string{"status": "ok"})
			return
		}
		if v.State == "unavailable" {
			writeJSON(w, 503, map[string]string{"status": "unavailable"})
			return
		}
		problem(w, 503, "engine_unavailable", "Engine observation unavailable")
	})
	m.HandleFunc("GET "+prefix+"/operations", a.operations)
	m.HandleFunc("POST "+prefix+"/operations", a.submitOperation)
	m.HandleFunc("GET /v1/operations/{id}", a.operation)
	m.HandleFunc("GET "+prefix+"/artifacts", a.artifacts)
	m.HandleFunc("GET "+prefix+"/artifacts/{id}", a.artifactDetail)
	m.HandleFunc("GET "+prefix+"/deployments", a.deploymentList)
	m.HandleFunc("GET "+prefix+"/deployments/{id}", a.deploymentDetail)
	calls := make(chan struct{}, 8)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if lifetime.Err() != nil {
			problem(w, 503, "connector_unavailable", "Connector unavailable")
			return
		}
		// Reject aliases, absolute-form requests, escapes and invalid HTTP methods
		// before mux canonicalization. No client headers are forwarded by Engine.
		if r.Host != connectorHost || r.URL.IsAbs() || r.URL.RawPath != "" || strings.Contains(r.RequestURI, "#") || strings.Contains(r.URL.Path, "//") || path.Clean(r.URL.Path) != r.URL.Path || len(r.URL.RawQuery) > 4096 || (r.Method != "GET" && r.Method != "POST") {
			problem(w, 400, "invalid_request", "Invalid connector request")
			return
		}
		if len(r.Header.Values("Authorization")) != 0 || len(r.Header.Values("Cookie")) != 0 || len(r.Header.Values("Proxy-Authorization")) != 0 || len(r.Header.Values("Upgrade")) != 0 {
			problem(w, 400, "invalid_request", "Invalid connector headers")
			return
		}
		if r.Method == "GET" && (r.ContentLength != 0 || len(r.TransferEncoding) != 0 || len(r.Header.Values("Idempotency-Key")) != 0) {
			problem(w, 400, "invalid_request", "Invalid read request")
			return
		}
		if r.Method == "POST" && (r.URL.Path != prefix+"/operations" || len(r.Header.Values("Content-Type")) != 1 || r.ContentLength > 4096) {
			problem(w, 400, "invalid_request", "Invalid submission request")
			return
		}
		if r.URL.RawQuery != "" && r.URL.Path != prefix+"/operations" && r.URL.Path != prefix+"/artifacts" && r.URL.Path != prefix+"/deployments" {
			problem(w, 422, "invalid_request", "Invalid query")
			return
		}
		select {
		case calls <- struct{}{}:
			defer func() { <-calls }()
		default:
			problem(w, 429, "rate_limited", "Connector busy")
			return
		}
		ctx, cancel := context.WithCancel(r.Context())
		stop := context.AfterFunc(lifetime, cancel)
		defer func() { stop(); cancel() }()
		if lifetime.Err() != nil {
			problem(w, 503, "connector_unavailable", "Connector unavailable")
			return
		}
		// Reject unknown routes without passing them to the host Engine.
		h, pattern := m.Handler(r)
		if pattern == "" {
			problem(w, 404, "not_found", "Resource not found")
			return
		}
		_ = h
		m.ServeHTTP(w, r.WithContext(ctx))
	})
}

func runHostConnector() error {
	cfg, err := loadConnectorConfig(time.Now())
	if err != nil {
		return err
	}
	l, err := listenConnector(cfg.socket)
	if err != nil {
		return err
	}
	defer l.Close()
	signals, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	lifetime, cancel := context.WithDeadline(signals, cfg.expires)
	defer cancel()
	e := newEngine(cfg.engine)
	server := &http.Server{Handler: connectorHandler(e, lifetime), ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 10 * time.Second, MaxHeaderBytes: 8 * 1024, BaseContext: func(net.Listener) context.Context { return lifetime }}
	done := make(chan error, 1)
	go func() { done <- server.Serve(l) }()
	select {
	case err := <-done:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return errors.New("connector listener failed")
	case <-lifetime.Done():
		// Immediate close: accepted Engine writes remain uncertain, never undone.
		_ = server.Close()
		<-done
		return nil
	}
}
