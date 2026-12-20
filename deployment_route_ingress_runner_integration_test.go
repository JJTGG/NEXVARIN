package main

import (
	"context"
	"testing"
	"time"
)

func newDeploymentRouteIngressRunnerForTest(
	fixture *deploymentRouteReconcileIntegrationFixture,
	adapter deploymentRouteReconcileAdapter,
	workerID string,
) deploymentRouteIngressRunner {
	reconciler := newDeploymentRouteReconcilerForTest(
		fixture,
		adapter,
	)

	return deploymentRouteIngressRunner{
		Pool:          fixture.pool,
		WorkerID:      workerID,
		ServerName:    "nexvarin",
		Reconciler:    reconciler,
		LeaseDuration: time.Minute,
		PollInterval:  10 * time.Millisecond,
	}
}

func TestDeploymentRouteIngressRunnerIntegrationDoesNotProcessWhenScopeLockIsHeld(
	t *testing.T,
) {
	fixture := newDeploymentRouteReconcileIntegrationFixture(t)

	ctx, cancel := context.WithTimeout(
		context.Background(),
		20*time.Second,
	)
	defer cancel()

	connection, err := fixture.pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire lock-holding connection: %v", err)
	}
	defer connection.Release()

	lockKey := deploymentRouteCaddyScopeAdvisoryLockKey("nexvarin")

	var locked bool
	if err := connection.QueryRow(
		ctx,
		"SELECT pg_try_advisory_lock($1::bigint)",
		lockKey,
	).Scan(&locked); err != nil {
		t.Fatalf("acquire Caddy scope advisory lock: %v", err)
	}
	if !locked {
		t.Fatal("test connection could not acquire Caddy scope lock")
	}

	runner := newDeploymentRouteIngressRunnerForTest(
		fixture,
		&deploymentRouteReconcileScriptedAdapter{},
		"ingress-controller-a",
	)

	processed, err := runner.RunOnce(ctx)
	if err != nil {
		t.Fatalf("run ingress controller while scope lock is held: %v", err)
	}
	if processed {
		t.Error("processed = true while another session holds the Caddy scope lock")
	}

	var stillLocked bool
	if err := connection.QueryRow(
		ctx,
		`
			SELECT EXISTS (
				SELECT 1
				FROM pg_locks
				WHERE pid = pg_backend_pid()
				  AND locktype = 'advisory'
				  AND granted
			)
		`,
	).Scan(&stillLocked); err != nil {
		t.Fatalf("verify original advisory lock remains held: %v", err)
	}
	if !stillLocked {
		t.Error("original database session unexpectedly lost its advisory lock")
	}

	var unlocked bool
	if err := connection.QueryRow(
		ctx,
		"SELECT pg_advisory_unlock($1::bigint)",
		lockKey,
	).Scan(&unlocked); err != nil {
		t.Fatalf("release test advisory lock: %v", err)
	}
	if !unlocked {
		t.Error("test connection did not release its advisory lock")
	}
}

func TestDeploymentRouteIngressRunnerIntegrationReconcilesDueRoute(
	t *testing.T,
) {
	fixture := newDeploymentRouteReconcileIntegrationFixture(t)

	ctx, cancel := context.WithTimeout(
		context.Background(),
		30*time.Second,
	)
	defer cancel()

	if err := fixture.prepareDeploymentReady(
		ctx,
		fixture.deploymentID,
	); err != nil {
		t.Fatalf("prepare deployment as ready: %v", err)
	}

	created, err := fixture.createRouteForDeployment(
		ctx,
		fixture.deploymentID,
	)
	if err != nil {
		t.Fatalf("create deployment route: %v", err)
	}

	adapter := &deploymentRouteReconcileScriptedAdapter{}
	runner := newDeploymentRouteIngressRunnerForTest(
		fixture,
		adapter,
		"ingress-controller-a",
	)

	processed, err := runner.RunOnce(ctx)
	if err != nil {
		t.Fatalf("run ingress controller: %v", err)
	}
	if !processed {
		t.Fatal("processed = false, want true for a due deployment route")
	}

	if len(adapter.ensureRouteCalls) != 1 {
		t.Fatalf(
			"EnsureRoute calls = %d, want 1",
			len(adapter.ensureRouteCalls),
		)
	}

	if len(adapter.verifyActiveCalls) != 1 {
		t.Fatalf(
			"VerifyRouteActive calls = %d, want 1",
			len(adapter.verifyActiveCalls),
		)
	}

	if adapter.ensureRouteCalls[0] != adapter.verifyActiveCalls[0] {
		t.Error("verified route differs from the route supplied for installation")
	}

	if adapter.ensureRouteCalls[0].ID != caddyRouteIDPrefix+created.Route.ID {
		t.Errorf(
			"installed route ID = %q, want %q",
			adapter.ensureRouteCalls[0].ID,
			caddyRouteIDPrefix+created.Route.ID,
		)
	}

	assertDeploymentRouteReconcileObservation(
		t,
		ctx,
		fixture,
		"active",
		created.Route.Hostname,
		true,
	)

	processed, err = runner.RunOnce(ctx)
	if err != nil {
		t.Fatalf("run ingress controller after route convergence: %v", err)
	}
	if processed {
		t.Error("processed = true after the only route had converged")
	}

	if len(adapter.ensureRouteCalls) != 1 {
		t.Errorf(
			"EnsureRoute calls after convergence = %d, want 1",
			len(adapter.ensureRouteCalls),
		)
	}
}

func TestDeploymentRouteIngressRunnerIntegrationSerializesCompetingControllers(
	t *testing.T,
) {
	fixture := newDeploymentRouteReconcileIntegrationFixture(t)

	ctx, cancel := context.WithTimeout(
		context.Background(),
		30*time.Second,
	)
	defer cancel()

	if err := fixture.prepareDeploymentReady(
		ctx,
		fixture.deploymentID,
	); err != nil {
		t.Fatalf("prepare deployment as ready: %v", err)
	}

	if _, err := fixture.createRouteForDeployment(
		ctx,
		fixture.deploymentID,
	); err != nil {
		t.Fatalf("create deployment route: %v", err)
	}

	mutationStarted := make(chan struct{})
	allowMutation := make(chan struct{})
	firstResult := make(chan struct {
		processed bool
		err       error
	}, 1)

	adapter := &deploymentRouteReconcileScriptedAdapter{
		ensureRouteFn: func(
			ctx context.Context,
			expected caddyRouteConfig,
		) (caddyRouteMutationResult, error) {
			close(mutationStarted)

			select {
			case <-allowMutation:
				return caddyRouteMutationResult{
					Kind:    caddyRouteMutationAdded,
					Changed: true,
				}, nil
			case <-ctx.Done():
				return caddyRouteMutationResult{}, ctx.Err()
			}
		},
	}

	firstRunner := newDeploymentRouteIngressRunnerForTest(
		fixture,
		adapter,
		"ingress-controller-a",
	)
	secondRunner := newDeploymentRouteIngressRunnerForTest(
		fixture,
		&deploymentRouteReconcileScriptedAdapter{},
		"ingress-controller-b",
	)

	go func() {
		processed, err := firstRunner.RunOnce(ctx)
		firstResult <- struct {
			processed bool
			err       error
		}{
			processed: processed,
			err:       err,
		}
	}()

	select {
	case <-mutationStarted:
	case <-ctx.Done():
		t.Fatal("first controller did not reach its Caddy mutation")
	}

	secondProcessed, err := secondRunner.RunOnce(ctx)
	if err != nil {
		t.Fatalf("run competing ingress controller: %v", err)
	}
	if secondProcessed {
		t.Error("second controller processed a route while the first held the Caddy scope lock")
	}

	close(allowMutation)

	select {
	case result := <-firstResult:
		if result.err != nil {
			t.Fatalf("first ingress controller: %v", result.err)
		}
		if !result.processed {
			t.Error("first controller processed = false, want true")
		}
	case <-ctx.Done():
		t.Fatal("first controller did not finish after mutation was released")
	}

	if len(adapter.ensureRouteCalls) != 1 {
		t.Errorf(
			"first controller EnsureRoute calls = %d, want 1",
			len(adapter.ensureRouteCalls),
		)
	}
}

func TestDeploymentRouteIngressRunnerIntegrationDiscardsConnectionAfterLockReleaseFailure(
	t *testing.T,
) {
	fixture := newDeploymentRouteReconcileIntegrationFixture(t)

	ctx, cancel := context.WithTimeout(
		context.Background(),
		20*time.Second,
	)
	defer cancel()

	baselineAcquired := fixture.pool.Stat().AcquiredConns()

	connection, err := fixture.pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire lock-holding connection: %v", err)
	}

	var backendPID int32
	if err := connection.QueryRow(
		ctx,
		"SELECT pg_backend_pid()",
	).Scan(&backendPID); err != nil {
		connection.Release()
		t.Fatalf("get lock-holding backend PID: %v", err)
	}

	lockKey := deploymentRouteCaddyScopeAdvisoryLockKey("nexvarin")

	var locked bool
	if err := connection.QueryRow(
		ctx,
		"SELECT pg_try_advisory_lock($1::bigint)",
		lockKey,
	).Scan(&locked); err != nil {
		connection.Release()
		t.Fatalf("acquire Caddy scope advisory lock: %v", err)
	}
	if !locked {
		connection.Release()
		t.Fatal("test connection could not acquire Caddy scope lock")
	}

	var terminated bool
	if err := fixture.pool.QueryRow(
		ctx,
		"SELECT pg_terminate_backend($1)",
		backendPID,
	).Scan(&terminated); err != nil {
		connection.Release()
		t.Fatalf("terminate lock-holding PostgreSQL backend: %v", err)
	}
	if !terminated {
		connection.Release()
		t.Fatal("PostgreSQL did not terminate the lock-holding backend")
	}

	backendStopped := false
	for {
		var backendExists bool
		if err := fixture.pool.QueryRow(
			ctx,
			`
				SELECT EXISTS (
					SELECT 1
					FROM pg_stat_activity
					WHERE pid = $1
				)
			`,
			backendPID,
		).Scan(&backendExists); err != nil {
			connection.Release()
			t.Fatalf("check terminated PostgreSQL backend: %v", err)
		}

		if !backendExists {
			backendStopped = true
			break
		}

		select {
		case <-ctx.Done():
			connection.Release()
			t.Fatalf("PostgreSQL backend %d did not stop: %v", backendPID, ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}

	if !backendStopped {
		connection.Release()
		t.Fatalf("PostgreSQL backend %d is still active", backendPID)
	}

	err = releaseDeploymentRouteIngressScopeLock(
		connection,
		lockKey,
	)
	if err == nil {
		t.Fatal("release lock error = nil, want an error for the terminated session")
	}

	if acquired := fixture.pool.Stat().AcquiredConns(); acquired != baselineAcquired {
		t.Errorf(
			"acquired pool connections after failed release = %d, want baseline %d",
			acquired,
			baselineAcquired,
		)
	}

	replacement, err := fixture.pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire replacement database connection: %v", err)
	}
	defer replacement.Release()

	var replacementPID int32
	if err := replacement.QueryRow(
		ctx,
		"SELECT pg_backend_pid()",
	).Scan(&replacementPID); err != nil {
		t.Fatalf("get replacement backend PID: %v", err)
	}

	if replacementPID == backendPID {
		t.Errorf(
			"replacement connection reused terminated backend PID %d",
			backendPID,
		)
	}
}

func TestIngressRepairsMissingActiveRoute(t *testing.T) {
	caddy := startCaddyAdminIntegration(t)
	fixture := newDeploymentRouteReconcileIntegrationFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	adapter := caddyRouteMutator{
		Client:        caddy.client,
		ServerName:    "nexvarin",
		PreviewSuffix: "preview.example.test",
	}
	runner := newDeploymentRouteIngressRunnerForTest(fixture, adapter, "drift-check")
	step := func(want bool) {
		t.Helper()
		if processed, err := runner.RunOnce(ctx); err != nil || processed != want {
			t.Fatalf("ingress processed=%t, want %t, err=%v", processed, want, err)
		}
	}
	step(false)
	if err := fixture.prepareDeploymentReady(ctx, fixture.deploymentID); err != nil {
		t.Fatal(err)
	}
	step(true)
	pending := assertDeploymentRouteReconcileObservation(t, ctx, fixture, "pending", "", false)
	step(true)
	active := assertDeploymentRouteReconcileObservation(t, ctx, fixture, "active", pending.Hostname, true)
	step(false)

	// Remove only the fixture route from live configuration, leaving
	// PostgreSQL's desired and observed generations unchanged.
	if _, err := adapter.RemoveRoute(ctx, caddyRouteIDPrefix+active.ID, active.Hostname); err != nil {
		t.Fatal(err)
	}
	routes, _ := caddy.readServerRoutes(t)
	if len(caddyAdminIntegrationNamespaceRoutes(t, routes)) != 0 {
		t.Fatal("fixture route still present before drift check")
	}
	if _, err := fixture.pool.Exec(ctx, `
		UPDATE deployment_routes SET last_reconciled_at=clock_timestamp()-interval '6 minutes'
		WHERE id=$1::uuid
	`, active.ID); err != nil {
		t.Fatal(err)
	}
	step(true)
	repaired := assertDeploymentRouteReconcileObservation(t, ctx, fixture, "active", active.Hostname, true)
	if repaired.ID != active.ID || repaired.DesiredGeneration != active.DesiredGeneration {
		t.Fatal("repair changed route identity or desired generation")
	}
	routes, _ = caddy.readServerRoutes(t)
	ns := caddyAdminIntegrationNamespaceRoutes(t, routes)
	if len(routes) != 2 || len(ns) != 1 || routes[1]["@id"] != caddyAdminIntegrationOperatorRouteID {
		t.Fatal("unexpected Caddy inventory after repair")
	}
	installed, ok := ns[0].(map[string]any)
	if !ok || installed["@id"] != caddyRouteIDPrefix+active.ID {
		t.Fatal("wrong route restored")
	}
	step(false)
}
