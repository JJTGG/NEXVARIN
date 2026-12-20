package main

import (
	"context"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

type operationWorkerDeployTestInspector struct {
	result operationWorkerDeployRuntimeResult
	calls  int
	digest string
}

func (inspector *operationWorkerDeployTestInspector) InspectReady(_ context.Context, _ operationWorkerDeployRuntimeRequest, digest string) (operationWorkerDeployRuntimeResult, error) {
	inspector.calls++
	inspector.digest = digest
	return inspector.result, nil
}

func TestUncertainDeploymentReconciliationIntegration(t *testing.T) {
	for _, test := range []string{"adopt", "not-ready", "different-instance", "tampered-archive", "cancelled-uncertainty", "history-rollback"} {
		t.Run(test, func(t *testing.T) {
			original := operationWorkerDeployRuntimeResult{
				RuntimeInstanceReference: "original-instance",
				UpstreamAddress:          "127.0.0.1:32781",
				ReadinessVerified:        true,
			}
			runtime := &operationWorkerDeployExecutorTestRuntime{result: original}
			fixture, task, artifact, executor := newOperationWorkerDeployExecutorTestFixture(t, runtime)
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if result := executor.Execute(ctx, task); result.Disposition != operationExecutionSucceeded {
				t.Fatalf("prepare ready deployment: %+v", result)
			}
			id := task.Claimed.Operation.ID
			if _, err := markOperationNeedsReconciliation(ctx, fixture.pool, id, task.Claimed.LeaseOwner, "deployment_outcome_unknown", "uncertain persistence"); err != nil {
				t.Fatal(err)
			}

			// The ready record predates operation completion. It must not
			// be discovered by ingress until the uncertainty is resolved.
			if _, err := findNextDeploymentWithoutRoute(ctx, fixture.pool); err != errDeploymentRouteCandidateNotFound {
				t.Fatalf("uncertain deployment was eligible for route discovery: %v", err)
			}
			inspector := &operationWorkerDeployTestInspector{result: original}
			switch test {
			case "not-ready":
				inspector.result.ReadinessVerified = false
			case "different-instance":
				inspector.result.RuntimeInstanceReference = "replacement-instance"
			case "tampered-archive":
				if err := os.WriteFile(artifact.ArtifactReference, []byte("tampered"), 0600); err != nil {
					t.Fatal(err)
				}
			case "cancelled-uncertainty":
				if _, err := fixture.pool.Exec(ctx, `
					INSERT INTO operation_events (project_id, operation_id, event_type, from_status, to_status)
					VALUES ($1::uuid, $2::uuid, 'operation.cancel_requested', 'running', 'cancel_requested')
				`, fixture.projectID, id); err != nil {
					t.Fatal(err)
				}
			case "history-rollback":
				installOperationOutcomeHistoryFailureTrigger(t, fixture)
			}

			reconciler := operationWorkerDeployReconciler{
				Pool:              fixture.pool,
				ArtifactDirectory: executor.ArtifactDirectory,
				Runtime:           inspector,
			}
			err := reconciler.ReconcileOnce(ctx, "test-reconciler")
			if (err != nil) != (test == "history-rollback") {
				t.Fatalf("unexpected reconciliation error: %v", err)
			}
			if err == nil {
				if err := reconciler.ReconcileOnce(ctx, "test-reconciler"); err != nil {
					t.Fatal(err)
				}
			}
			var status, observed, instance string
			var attempts, events int
			var upstream *string
			var finished bool
			err = fixture.pool.QueryRow(ctx, `
				SELECT o.status, d.observed_state, d.runtime_instance_ref, d.upstream_address,
				       o.attempt_count, o.finished_at IS NOT NULL,
				       (SELECT count(*) FROM operation_events e WHERE e.operation_id=o.id
				        AND e.event_type='operation.succeeded' AND e.details->>'reconciled'='true')
				FROM operations o JOIN deployments d ON d.last_operation_id=o.id
				WHERE o.id=$1::uuid
			`, id).Scan(&status, &observed, &instance, &upstream, &attempts, &finished, &events)
			if err != nil || attempts != task.Claimed.Operation.AttemptCount || instance != original.RuntimeInstanceReference {
				t.Fatalf("operation or deployment identity changed: %v", err)
			}
			expectedCalls := 1
			switch test {
			case "adopt":
				if status != "succeeded" || observed != "ready" || !finished || events != 1 || upstream == nil || *upstream != original.UpstreamAddress {
					t.Fatal("verified adoption did not commit atomically")
				}
				if candidate, err := findNextDeploymentWithoutRoute(ctx, fixture.pool); err != nil || candidate.DeploymentID != runtime.request.DeploymentID {
					t.Fatalf("adopted deployment not discoverable: %v", err)
				}
			case "history-rollback", "cancelled-uncertainty":
				if status != "needs_reconciliation" || observed != "ready" || finished || events != 0 {
					t.Fatal("operation changed without an authorized successful adoption")
				}
				if test == "cancelled-uncertainty" {
					expectedCalls = 0
				}
			default:
				if status != "needs_reconciliation" || observed != "needs_reconciliation" || finished || events != 0 || upstream != nil {
					t.Fatal("unverified instance became ready or lost uncertainty")
				}
				if test == "tampered-archive" {
					expectedCalls = 0
				}
			}
			if inspector.calls != expectedCalls || (expectedCalls > 0 && !validOperationWorkerDeployPodmanDigest(inspector.digest)) {
				t.Fatal("inspector called unexpectedly or without verified image identity")
			}
		})
	}
}

func TestUncertainDeploymentPodmanInspectorRejectsUnsafeEvidence(t *testing.T) {
	for _, test := range []string{"absent", "stopped", "wrong-image", "wrong-label", "inspect-error"} {
		t.Run(test, func(t *testing.T) {
			request := newOperationWorkerDeployPodmanTestRequest(t)
			request.ApplicationPort = 8080
			digest := "sha256:" + strings.Repeat("b", 64)
			runtime, statePath, logPath := newOperationWorkerDeployPodmanTestRuntime(t, request, false)
			if test != "absent" {
				var containers []operationWorkerDeployPodmanContainer
				if err := json.Unmarshal(newOperationWorkerDeployPodmanTestContainer(request, test != "stopped"), &containers); err != nil {
					t.Fatal(err)
				}
				containers[0].Config.Labels[operationWorkerDeployPodmanApplicationPortLabel] = strconv.Itoa(request.ApplicationPort)
				containers[0].Image = digest
				if test == "wrong-image" {
					containers[0].Image = "sha256:" + strings.Repeat("c", 64)
				}
				if test == "wrong-label" {
					containers[0].Config.Labels[operationWorkerDeployPodmanDeploymentLabel] = "other"
				}
				if test == "inspect-error" {
					t.Setenv("FAKE_PODMAN_FAIL_INSPECT", "1")
				}
				data, err := json.Marshal(containers)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(statePath, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			result, err := runtime.InspectReady(context.Background(), request, digest)
			if err == nil || result.ReadinessVerified {
				t.Fatal("unsafe container evidence was accepted")
			}
			log := readOperationWorkerDeployPodmanTestLog(t, logPath)
			for _, command := range []string{"load ", "run ", "start ", "rm ", "port "} {
				if countOperationWorkerDeployPodmanTestCommands(log, command) != 0 {
					t.Fatalf("unexpected command during inspection: %s", command)
				}
			}
		})
	}
}
