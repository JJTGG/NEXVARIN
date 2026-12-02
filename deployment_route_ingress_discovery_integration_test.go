package main

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestDeploymentRouteIngressRunnerIntegrationDiscoversAndReconcilesDeployment(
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

	adapter := &deploymentRouteReconcileScriptedAdapter{}
	runner := newDeploymentRouteIngressRunnerForTest(
		fixture,
		adapter,
		"ingress-discovery-controller",
	)

	processed, err := runner.RunOnce(ctx)
	if err != nil {
		t.Fatalf("run ingress discovery cycle: %v", err)
	}
	if !processed {
		t.Fatal("processed = false, want true after route provisioning")
	}

	created, err := loadDeploymentRoute(
		ctx,
		fixture.pool,
		fixture.projectID,
		fixture.repositoryID,
		fixture.deploymentID,
	)
	if err != nil {
		t.Fatalf("load provisioned deployment route: %v", err)
	}

	if created.ObservedState != "pending" {
		t.Errorf(
			"new route observed state = %q, want pending before reconciliation",
			created.ObservedState,
		)
	}
	if created.Hostname == "" {
		t.Fatal("provisioned route hostname is empty")
	}

	if len(adapter.ensureRouteCalls) != 0 {
		t.Fatalf(
			"EnsureRoute calls during provisioning cycle = %d, want 0",
			len(adapter.ensureRouteCalls),
		)
	}

	previewAddress, err := fixture.loadPreviewAddress(
		ctx,
		fixture.deploymentID,
	)
	if err != nil {
		t.Fatalf("load preview address before reconciliation: %v", err)
	}
	if previewAddress != "" {
		t.Errorf(
			"preview address before Caddy verification = %q, want empty",
			previewAddress,
		)
	}

	processed, err = runner.RunOnce(ctx)
	if err != nil {
		t.Fatalf("run route reconciliation cycle: %v", err)
	}
	if !processed {
		t.Fatal("processed = false, want true while reconciling provisioned route")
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
		t.Error("verified Caddy route differs from the installed route")
	}

	expectedRouteID := caddyRouteIDPrefix + created.ID
	if adapter.ensureRouteCalls[0].ID != expectedRouteID {
		t.Errorf(
			"installed route ID = %q, want %q",
			adapter.ensureRouteCalls[0].ID,
			expectedRouteID,
		)
	}
	if adapter.ensureRouteCalls[0].Hostname != created.Hostname {
		t.Errorf(
			"installed hostname = %q, want %q",
			adapter.ensureRouteCalls[0].Hostname,
			created.Hostname,
		)
	}

	reconciled, err := loadDeploymentRoute(
		ctx,
		fixture.pool,
		fixture.projectID,
		fixture.repositoryID,
		fixture.deploymentID,
	)
	if err != nil {
		t.Fatalf("load reconciled deployment route: %v", err)
	}
	if reconciled.ObservedState != "active" {
		t.Errorf(
			"reconciled observed state = %q, want active",
			reconciled.ObservedState,
		)
	}
	if reconciled.ObservedGeneration == nil ||
		*reconciled.ObservedGeneration != reconciled.DesiredGeneration {
		t.Errorf(
			"observed generation = %v, want desired generation %d",
			reconciled.ObservedGeneration,
			reconciled.DesiredGeneration,
		)
	}

	previewAddress, err = fixture.loadPreviewAddress(
		ctx,
		fixture.deploymentID,
	)
	if err != nil {
		t.Fatalf("load confirmed preview address: %v", err)
	}
	if previewAddress != created.Hostname {
		t.Errorf(
			"confirmed preview address = %q, want %q",
			previewAddress,
			created.Hostname,
		)
	}

	processed, err = runner.RunOnce(ctx)
	if err != nil {
		t.Fatalf("run ingress controller after convergence: %v", err)
	}
	if processed {
		t.Error("processed = true after route convergence with no other candidates")
	}
	if len(adapter.ensureRouteCalls) != 1 {
		t.Errorf(
			"EnsureRoute calls after convergence = %d, want 1",
			len(adapter.ensureRouteCalls),
		)
	}
}

func TestDeploymentRouteIngressRunnerIntegrationPrioritizesDueRoutesOverDiscovery(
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
		t.Fatalf("prepare existing route deployment: %v", err)
	}

	existingRoute, err := fixture.createRouteForDeployment(
		ctx,
		fixture.deploymentID,
	)
	if err != nil {
		t.Fatalf("create existing due route: %v", err)
	}

	newDeploymentID, err := fixture.createAdditionalDeployment(ctx)
	if err != nil {
		t.Fatalf("create deployment for discovery: %v", err)
	}
	if err := fixture.prepareDeploymentReady(ctx, newDeploymentID); err != nil {
		t.Fatalf("prepare discovery deployment as ready: %v", err)
	}

	adapter := &deploymentRouteReconcileScriptedAdapter{}
	runner := newDeploymentRouteIngressRunnerForTest(
		fixture,
		adapter,
		"ingress-priority-controller",
	)

	processed, err := runner.RunOnce(ctx)
	if err != nil {
		t.Fatalf("run ingress controller with due route and new deployment: %v", err)
	}
	if !processed {
		t.Fatal("processed = false, want true for due route reconciliation")
	}

	if len(adapter.ensureRouteCalls) != 1 {
		t.Fatalf(
			"EnsureRoute calls after first cycle = %d, want 1",
			len(adapter.ensureRouteCalls),
		)
	}
	if adapter.ensureRouteCalls[0].ID != caddyRouteIDPrefix+existingRoute.Route.ID {
		t.Errorf(
			"first reconciled route ID = %q, want existing due route %q",
			adapter.ensureRouteCalls[0].ID,
			caddyRouteIDPrefix+existingRoute.Route.ID,
		)
	}

	_, err = loadDeploymentRoute(
		ctx,
		fixture.pool,
		fixture.projectID,
		fixture.repositoryID,
		newDeploymentID,
	)
	if !errors.Is(err, errDeploymentRouteNotFound) {
		t.Fatalf(
			"new deployment route lookup error after due-route cycle = %v, want route not found",
			err,
		)
	}

	processed, err = runner.RunOnce(ctx)
	if err != nil {
		t.Fatalf("run ingress discovery after due route convergence: %v", err)
	}
	if !processed {
		t.Fatal("processed = false, want true after discovering the next deployment")
	}

	discovered, err := loadDeploymentRoute(
		ctx,
		fixture.pool,
		fixture.projectID,
		fixture.repositoryID,
		newDeploymentID,
	)
	if err != nil {
		t.Fatalf("load route discovered after due route convergence: %v", err)
	}
	if discovered.ObservedState != "pending" {
		t.Errorf(
			"newly discovered route observed state = %q, want pending",
			discovered.ObservedState,
		)
	}

	processed, err = runner.RunOnce(ctx)
	if err != nil {
		t.Fatalf("run reconciliation for newly discovered route: %v", err)
	}
	if !processed {
		t.Fatal("processed = false, want true while reconciling newly discovered route")
	}

	if len(adapter.ensureRouteCalls) != 2 {
		t.Errorf(
			"EnsureRoute calls after both routes converge = %d, want 2",
			len(adapter.ensureRouteCalls),
		)
	}
	if adapter.ensureRouteCalls[1].ID != caddyRouteIDPrefix+discovered.ID {
		t.Errorf(
			"second reconciled route ID = %q, want newly discovered route %q",
			adapter.ensureRouteCalls[1].ID,
			caddyRouteIDPrefix+discovered.ID,
		)
	}
}

func TestDeploymentRouteIngressRunnerIntegrationDiscoversOldestDeploymentFirst(
	t *testing.T,
) {
	fixture := newDeploymentRouteReconcileIntegrationFixture(t)

	ctx, cancel := context.WithTimeout(
		context.Background(),
		30*time.Second,
	)
	defer cancel()

	secondDeploymentID, err := fixture.createAdditionalDeployment(ctx)
	if err != nil {
		t.Fatalf("create second deployment: %v", err)
	}

	if err := fixture.prepareDeploymentReady(ctx, fixture.deploymentID); err != nil {
		t.Fatalf("prepare first deployment as ready: %v", err)
	}
	if err := fixture.prepareDeploymentReady(ctx, secondDeploymentID); err != nil {
		t.Fatalf("prepare second deployment as ready: %v", err)
	}

	oldest := time.Date(
		2026,
		time.January,
		1,
		0,
		0,
		0,
		0,
		time.UTC,
	)
	setDeploymentRouteDiscoveryCreatedAt(
		t,
		fixture.deploymentRouteStoreIntegrationFixture,
		fixture.deploymentID,
		oldest,
	)
	setDeploymentRouteDiscoveryCreatedAt(
		t,
		fixture.deploymentRouteStoreIntegrationFixture,
		secondDeploymentID,
		oldest.Add(time.Hour),
	)

	runner := newDeploymentRouteIngressRunnerForTest(
		fixture,
		&deploymentRouteReconcileScriptedAdapter{},
		"ingress-order-controller",
	)

	processed, err := runner.RunOnce(ctx)
	if err != nil {
		t.Fatalf("run ingress discovery: %v", err)
	}
	if !processed {
		t.Fatal("processed = false, want true after discovering oldest deployment")
	}

	if _, err := loadDeploymentRoute(
		ctx,
		fixture.pool,
		fixture.projectID,
		fixture.repositoryID,
		fixture.deploymentID,
	); err != nil {
		t.Fatalf("oldest deployment did not receive a route: %v", err)
	}

	_, err = loadDeploymentRoute(
		ctx,
		fixture.pool,
		fixture.projectID,
		fixture.repositoryID,
		secondDeploymentID,
	)
	if !errors.Is(err, errDeploymentRouteNotFound) {
		t.Fatalf(
			"newer deployment route lookup error = %v, want route not found",
			err,
		)
	}
}

func TestDeploymentRouteIngressRunnerIntegrationConcurrentDiscoveryCreatesOneRoute(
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

	type result struct {
		processed bool
		err       error
	}

	start := make(chan struct{})
	results := make(chan result, 2)

	for _, workerID := range []string{
		"ingress-discovery-controller-a",
		"ingress-discovery-controller-b",
	} {
		runner := newDeploymentRouteIngressRunnerForTest(
			fixture,
			&deploymentRouteReconcileScriptedAdapter{},
			workerID,
		)

		go func(runner deploymentRouteIngressRunner) {
			<-start
			processed, err := runner.RunOnce(ctx)
			results <- result{
				processed: processed,
				err:       err,
			}
		}(runner)
	}

	close(start)

	for range 2 {
		select {
		case outcome := <-results:
			if outcome.err != nil {
				t.Fatalf("concurrent ingress discovery: %v", outcome.err)
			}
		case <-ctx.Done():
			t.Fatalf("concurrent ingress discovery did not finish: %v", ctx.Err())
		}
	}

	var routeCount int
	if err := fixture.pool.QueryRow(
		ctx,
		`
			SELECT count(*)
			FROM deployment_routes
			WHERE project_id = $1::uuid
			  AND repository_id = $2::uuid
			  AND deployment_id = $3::uuid
		`,
		fixture.projectID,
		fixture.repositoryID,
		fixture.deploymentID,
	).Scan(&routeCount); err != nil {
		t.Fatalf("count concurrently provisioned deployment routes: %v", err)
	}

	if routeCount != 1 {
		t.Errorf(
			"routes created by competing discovery controllers = %d, want exactly 1",
			routeCount,
		)
	}
}
