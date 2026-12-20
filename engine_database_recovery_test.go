package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"
)

// The fixture pool already connects directly to PostgreSQL. Only child
// processes created after this point use the interruptible TCP path.
type engineDatabaseGate struct {
	mu      sync.Mutex
	offline bool
	clients map[net.Conn]struct{}
}

func startEngineDatabaseGate(t *testing.T) *engineDatabaseGate {
	t.Helper()
	u, err := url.Parse(os.Getenv("TEST_DATABASE_URL"))
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") ||
		u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Query().Get("host") != "" {
		t.Fatal("outage fixture requires a disposable IPv4 loopback PostgreSQL URL with explicit port")
	}
	upstream := u.Host
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	u.Host = listener.Addr().String()
	t.Setenv("TEST_DATABASE_URL", u.String())
	gate := &engineDatabaseGate{clients: make(map[net.Conn]struct{})}
	var handlers sync.WaitGroup
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			gate.mu.Lock()
			if gate.offline {
				gate.mu.Unlock()
				_ = client.Close()
				continue
			}
			gate.clients[client] = struct{}{}
			gate.mu.Unlock()
			handlers.Add(1)
			go func() {
				defer handlers.Done()
				defer func() {
					_ = client.Close()
					gate.mu.Lock()
					delete(gate.clients, client)
					gate.mu.Unlock()
				}()
				db, err := net.DialTimeout("tcp4", upstream, 2*time.Second)
				if err != nil {
					return
				}
				copied := make(chan struct{})
				go func() {
					_, _ = io.Copy(db, client)
					_ = db.Close()
					close(copied)
				}()
				_, _ = io.Copy(client, db)
				_ = client.Close()
				_ = db.Close()
				<-copied
			}()
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		<-done
		gate.disconnect()
		handlers.Wait()
	})
	return gate
}

func (gate *engineDatabaseGate) disconnect() {
	gate.mu.Lock()
	defer gate.mu.Unlock()
	gate.offline = true
	for client := range gate.clients {
		_ = client.Close()
	}
}

func (gate *engineDatabaseGate) verifyOutage(t *testing.T, fixture *operationStoreTestFixture, engine *engineTestOrchestrator, binary string, workerEnv []string, path string, body []byte, id string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	engine.worker.assertAlive(t)
	engine.ingress.assertAlive(t)
	gate.disconnect()
	for child, kind := range map[*engineTestProcess]string{
		engine.worker:  "run operation worker:",
		engine.ingress: "run deployment route ingress controller:",
	} {
		select {
		case <-child.done:
			child.stopped = true
			var exit *exec.ExitError
			if !errors.As(child.waitErr, &exit) || exit.ExitCode() != 1 || child.output.engineFailureKind() != kind {
				t.Fatalf("unexpected %s exit during database interruption", child.name)
			}
		case <-ctx.Done():
			t.Fatalf("%s did not report database failure", child.name)
		}
	}
	live, _, _, liveErr := engine.api.request(ctx, http.MethodGet, "/health/live", false, "", nil)
	ready, _, data, readyErr := engine.api.request(ctx, http.MethodGet, "/health/ready", false, "", nil)
	var health healthResponse
	if liveErr != nil || live != http.StatusOK || readyErr != nil || ready != http.StatusServiceUnavailable ||
		json.Unmarshal(data, &health) != nil || health.Status != "unavailable" {
		t.Fatal("API did not distinguish liveness from database readiness")
	}
	status, _, _, err := engine.api.request(ctx, http.MethodPost, path+"/operations", true, "offline-build", body)
	if err != nil || status != http.StatusServiceUnavailable {
		t.Fatal("expected explicit server failure for unavailable storage")
	}
	var intact bool
	err = fixture.pool.QueryRow(ctx, `
		SELECT count(*)=1 AND bool_and(id=$1::uuid AND status='succeeded')
		FROM operations WHERE project_id=$2::uuid AND repository_id=$3::uuid
	`, id, fixture.projectID, fixture.repositoryID).Scan(&intact)
	if err != nil || !intact {
		t.Fatal("unexpected durable state during database interruption")
	}
	gate.mu.Lock()
	gate.offline = false
	gate.mu.Unlock()
	engine.api.waitReady(t, ctx, engine.control)
	engine.worker = startEngineTestProcess(t, "worker", binary, workerEnv)
	engine.worker.waitForStartup(t, ctx, "operation worker starting")
	engine.ingress = startEngineTestProcess(t, "ingress", binary, engine.ingressEnvironment)
	engine.ingress.waitForStartup(t, ctx, "deployment route ingress controller starting")
	t.Log("verified database connectivity loss, API readiness recovery and supervised restarts")
}
