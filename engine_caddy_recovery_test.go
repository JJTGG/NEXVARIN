package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// Only the compiled ingress process uses this socket. Independent checks
// continue to read Caddy directly through its private admin socket.
type engineCaddyGate struct {
	socket  string
	online  atomic.Bool
	outages atomic.Int32
	writes  atomic.Int32
	applied chan struct{}
}

func startEngineCaddyGate(t *testing.T, upstream string) *engineCaddyGate {
	t.Helper()
	root, err := os.MkdirTemp("", "nx-gate-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Error("remove Caddy gate directory")
		}
	})
	gate := &engineCaddyGate{socket: filepath.Join(root, "admin.sock"), applied: make(chan struct{})}
	listener, err := net.Listen("unix", gate.socket)
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", upstream)
		},
	}
	t.Cleanup(transport.CloseIdleConnections)
	proxy := &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.URL.Scheme = "http"
			r.Out.URL.Host = caddyAdminURLHost
			r.Out.Host = r.In.Host
		},
		ModifyResponse: func(resp *http.Response) error {
			if resp.Request.Method != http.MethodGet && resp.StatusCode/100 == 2 && gate.writes.Load() == 1 {
				close(gate.applied)
				// Hold the acknowledgement until the controller dies.
				<-resp.Request.Context().Done()
				return context.Canceled
			}
			return nil
		},
	}
	server := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !gate.online.Load() {
				gate.outages.Add(1)
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			if r.Method != http.MethodGet && gate.writes.Add(1) != 1 {
				w.WriteHeader(http.StatusConflict)
				return
			}
			proxy.ServeHTTP(w, r)
		}),
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() {
		_ = server.Close()
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Error("Caddy gate exited unexpectedly")
		}
	})
	return gate
}

func crashEngineChild(t *testing.T, child *engineTestProcess) {
	t.Helper()
	child.assertAlive(t)
	if err := child.command.Process.Kill(); err != nil {
		t.Fatal("could not interrupt test child")
	}
	select {
	case <-child.done:
		child.stopped = true
		var exit *exec.ExitError
		if !errors.As(child.waitErr, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			t.Fatal("unexpected child exit during forced interruption")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("could not reap interrupted child")
	}
}

func (gate *engineCaddyGate) interruptIngress(t *testing.T, fixture *operationStoreTestFixture, engine *engineTestOrchestrator, binary, deploymentID string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var id string
	for {
		engine.ingress.assertAlive(t)
		err := fixture.pool.QueryRow(ctx, `
			SELECT COALESCE(max(r.id::text), '') FROM deployment_routes r
			JOIN deployments d ON d.id=r.deployment_id
			WHERE d.id=$1::uuid AND r.observed_state <> 'active'
			  AND r.lease_owner IS NULL AND r.last_error_code IS NOT NULL
			  AND d.preview_address IS NULL
		`, deploymentID).Scan(&id)
		if err != nil {
			t.Fatal("cannot observe route during Caddy outage")
		}
		if id != "" && gate.outages.Load() > 0 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("no durable retry during Caddy outage")
		case <-time.After(100 * time.Millisecond):
		}
	}
	routes, _ := engine.caddy.readServerRoutes(t)
	if len(caddyAdminIntegrationNamespaceRoutes(t, routes)) != 0 {
		t.Fatal("unexpected preview route during admin outage")
	}
	gate.online.Store(true)
	select {
	case <-gate.applied:
		crashEngineChild(t, engine.ingress)
	case <-ctx.Done():
		t.Fatal("Caddy did not accept a mutation after admin recovery")
	}
	routes, _ = engine.caddy.readServerRoutes(t)
	ns := caddyAdminIntegrationNamespaceRoutes(t, routes)
	if len(ns) != 1 {
		t.Fatal("expected one applied preview route")
	}
	installed, ok := ns[0].(map[string]any)
	if !ok || installed["@id"] != "nexvarin-route-"+id {
		t.Fatal("missing applied route after acknowledgement loss")
	}
	var pending bool
	if err := fixture.pool.QueryRow(ctx, `
		SELECT r.observed_state <> 'active' AND d.preview_address IS NULL AND r.lease_owner IS NOT NULL
		FROM deployment_routes r JOIN deployments d ON d.id=r.deployment_id
		WHERE r.id=$1::uuid AND d.id=$2::uuid
	`, id, deploymentID).Scan(&pending); err != nil || !pending {
		t.Fatal("unverified route activation after ingress crash")
	}
	engine.ingress = startEngineTestProcess(t, "ingress", binary, engine.ingressEnvironment)
	engine.ingress.waitForStartup(t, ctx, "deployment route ingress controller starting")
	return id
}
