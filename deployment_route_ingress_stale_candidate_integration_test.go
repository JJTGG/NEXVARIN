package main

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestDeploymentRouteIngressRunnerIntegrationRejectsStaleCandidates(
	t *testing.T,
) {
	tests := []struct {
		name   string
		update string
	}{
		{
			name: "deployment becomes inactive",
			update: `
				UPDATE deployments
				SET desired_state = 'inactive'
				WHERE id = $1::uuid
			`,
		},
		{
			name: "deployment becomes deleted",
			update: `
				UPDATE deployments
				SET deleted_at = clock_timestamp()
				WHERE id = $1::uuid
			`,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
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

			lockTx, err := fixture.pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin deployment lock transaction: %v", err)
			}
			defer func() {
				_ = lockTx.Rollback(context.Background())
			}()

			var lockedDeploymentID string
			if err := lockTx.QueryRow(
				ctx,
				`
					SELECT id::text
					FROM deployments
					WHERE id = $1::uuid
					FOR UPDATE
				`,
				fixture.deploymentID,
			).Scan(&lockedDeploymentID); err != nil {
				t.Fatalf("lock deployment row: %v", err)
			}

			if lockedDeploymentID != fixture.deploymentID {
				t.Fatalf(
					"locked deployment ID = %q, want %q",
					lockedDeploymentID,
					fixture.deploymentID,
				)
			}

			adapter := &deploymentRouteReconcileScriptedAdapter{}
			runner := newDeploymentRouteIngressRunnerForTest(
				fixture,
				adapter,
				"ingress-stale-candidate-controller",
			)

			type runnerResult struct {
				processed bool
				err       error
			}

			resultChannel := make(chan runnerResult, 1)

			go func() {
				processed, err := runner.RunOnce(ctx)
				resultChannel <- runnerResult{
					processed: processed,
					err:       err,
				}
			}()

			// The runner must have discovered the deployment and reached
			// createDeploymentRoute's FOR SHARE eligibility check.
			// The existing FOR UPDATE lock makes that check wait.
			deadline := time.Now().Add(5 * time.Second)
			reachedEligibilityCheck := false

			for time.Now().Before(deadline) {
				var waiting bool
				err := fixture.pool.QueryRow(
					ctx,
					`
						SELECT EXISTS (
							SELECT 1
							FROM pg_stat_activity
							WHERE pid <> pg_backend_pid()
							  AND datname = current_database()
							  AND state = 'active'
							  AND wait_event_type = 'Lock'
							  AND query LIKE '%FOR SHARE%'
						)
					`,
				).Scan(&waiting)
				if err != nil {
					t.Fatalf(
						"inspect blocked deployment eligibility check: %v",
						err,
					)
				}

				if waiting {
					reachedEligibilityCheck = true
					break
				}

				select {
				case result := <-resultChannel:
					t.Fatalf(
						"runner finished before the eligibility check blocked: processed=%t error=%v",
						result.processed,
						result.err,
					)
				case <-ctx.Done():
					t.Fatalf(
						"waiting for deployment eligibility check: %v",
						ctx.Err(),
					)
				case <-time.After(10 * time.Millisecond):
				}
			}

			if !reachedEligibilityCheck {
				t.Fatal(
					"runner did not reach the blocked transactional eligibility check",
				)
			}

			if _, err := lockTx.Exec(
				ctx,
				test.update,
				fixture.deploymentID,
			); err != nil {
				t.Fatalf("make discovered deployment ineligible: %v", err)
			}

			if err := lockTx.Commit(ctx); err != nil {
				t.Fatalf("commit deployment state change: %v", err)
			}

			select {
			case result := <-resultChannel:
				if result.err != nil {
					t.Fatalf("run ingress controller: %v", result.err)
				}
				if !result.processed {
					t.Error(
						"processed = false, want true after rejecting stale candidate",
					)
				}
			case <-ctx.Done():
				t.Fatalf(
					"ingress runner did not finish after deployment lock release: %v",
					ctx.Err(),
				)
			}

			_, err = loadDeploymentRoute(
				ctx,
				fixture.pool,
				fixture.projectID,
				fixture.repositoryID,
				fixture.deploymentID,
			)
			if !errors.Is(err, errDeploymentRouteNotFound) {
				t.Fatalf(
					"route lookup error = %v, want no route for stale candidate",
					err,
				)
			}

			if len(adapter.ensureRouteCalls) != 0 {
				t.Errorf(
					"EnsureRoute calls = %d, want 0",
					len(adapter.ensureRouteCalls),
				)
			}

			if len(adapter.verifyActiveCalls) != 0 {
				t.Errorf(
					"VerifyRouteActive calls = %d, want 0",
					len(adapter.verifyActiveCalls),
				)
			}

			processed, err := runner.RunOnce(ctx)
			if err != nil {
				t.Fatalf(
					"run ingress controller after rejecting stale candidate: %v",
					err,
				)
			}
			if processed {
				t.Error(
					"processed = true after stale candidate was excluded from discovery",
				)
			}
		})
	}
}
