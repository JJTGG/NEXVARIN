package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The wrapper never fabricates a successful runtime response. It holds
// the worker at the boundary of a real detached Podman run.
const enginePodmanBarrier = `#!/bin/sh
set -eu
if [ "$1" != run ]; then exec "$NX_REAL_PODMAN" "$@"; fi
if [ "$NX_PHASE" = after ]; then "$NX_REAL_PODMAN" "$@"; fi
trap 'touch "$NX_GATE/exited"' EXIT
touch "$NX_GATE/reached"
for i in $(seq 1 300); do
    if [ ! -e "$NX_GATE/reached" ]; then exit 1; fi
    sleep 0.1
done
exit 1
`

func verifyWorkerCrashRecovery(t *testing.T, fixture *operationStoreTestFixture, engine *engineTestOrchestrator, binary string, env []string, podman string, storage []string, artifact artifactListItem) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	path := "/v1/projects/" + fixture.projectID + "/repositories/" + fixture.repositoryID + "/operations"
	body, err := json.Marshal(map[string]any{"operationType": "deploy", "artifactId": artifact.ID, "applicationPort": controlledGitFixturePort})
	if err != nil {
		t.Fatal(err)
	}
	ids := make(map[string]string)
	for _, phase := range []string{"before", "after"} {
		root := t.TempDir()
		wrapper := filepath.Join(root, "podman")
		if err := os.WriteFile(wrapper, []byte(enginePodmanBarrier), 0700); err != nil {
			t.Fatal(err)
		}
		childEnv := append([]string(nil), env...)
		for i, entry := range childEnv {
			if strings.HasPrefix(entry, "NEXVARIN_PODMAN_PATH=") {
				childEnv[i] = "NEXVARIN_PODMAN_PATH=" + wrapper
			}
		}
		childEnv = append(childEnv, "NX_GATE="+root, "NX_PHASE="+phase, "NX_REAL_PODMAN="+podman)
		if phase == "before" {
			restartEngineTestProcess(t, &engine.worker, binary, childEnv, "operation worker starting")
		} else {
			engine.worker = startEngineTestProcess(t, "worker", binary, childEnv)
			engine.worker.waitForStartup(t, ctx, "operation worker starting")
		}
		status, _, data, err := engine.api.request(ctx, http.MethodPost, path, true, "crash-"+phase, body)
		var op operationRecord
		if err != nil || status != http.StatusAccepted || json.Unmarshal(data, &op) != nil || op.ID == "" {
			t.Fatal("could not submit crash fixture")
		}
		ids[phase] = op.ID
		marker := filepath.Join(root, "reached")
		deadline := time.After(90 * time.Second)
		for {
			engine.worker.assertAlive(t)
			if _, err := os.Stat(marker); err == nil {
				break
			}
			select {
			case <-deadline:
				t.Fatalf("worker did not reach %s-run barrier", phase)
			case <-time.After(50 * time.Millisecond):
			}
		}
		crashEngineChild(t, engine.worker)
		if err := os.Remove(marker); err != nil {
			t.Fatal(err)
		}
		exitDeadline := time.After(5 * time.Second)
		for {
			if _, err := os.Stat(filepath.Join(root, "exited")); err == nil {
				break
			}
			select {
			case <-exitDeadline:
				t.Fatal("Podman barrier failed to exit")
			case <-time.After(25 * time.Millisecond):
			}
		}
		assertCrashInventory(t, ctx, fixture, podman, storage, op.ID, phase, "running")
	}
	engine.worker = startEngineTestProcess(t, "worker", binary, env)
	engine.worker.waitForStartup(t, ctx, "operation worker starting")
	for phase, id := range ids {
		for {
			engine.worker.assertAlive(t)
			status, _, data, err := engine.api.request(ctx, http.MethodGet, "/v1/operations/"+id, true, "", nil)
			var op operationRecord
			if err != nil || status != http.StatusOK || json.Unmarshal(data, &op) != nil || op.ID != id || op.AttemptCount != 1 {
				t.Fatal("crash recovery changed operation identity or attempt count")
			}
			if op.Status == operationStatusNeedsReconciliation && op.ErrorCode != nil && *op.ErrorCode == "worker_lease_expired" {
				break
			}
			if op.Status != operationStatusRunning {
				t.Fatal("unexpected operation outcome during lease expiry")
			}
			select {
			case <-ctx.Done():
				t.Fatal("expired operation was not fenced")
			case <-time.After(time.Second):
			}
		}
		status, headers, data, err := engine.api.request(ctx, http.MethodPost, path, true, "crash-"+phase, body)
		var replay operationRecord
		if err != nil || status != http.StatusOK || headers.Get("Idempotency-Replayed") != "true" || json.Unmarshal(data, &replay) != nil || replay.ID != id {
			t.Fatal("crash fixture replay created a new operation")
		}
		assertCrashInventory(t, ctx, fixture, podman, storage, id, phase, "needs_reconciliation")
	}
}

func assertCrashInventory(t *testing.T, ctx context.Context, fixture *operationStoreTestFixture, podman string, storage []string, id, phase, state string) {
	t.Helper()
	var deploymentID string
	err := fixture.pool.QueryRow(ctx, `
		SELECT d.id::text FROM deployments d JOIN operations o ON d.last_operation_id=o.id
		WHERE o.id=$1::uuid AND o.status=$2 AND o.attempt_count=1
		  AND d.project_id=$3::uuid AND d.repository_id=$4::uuid
		  AND d.observed_state <> 'ready' AND d.preview_address IS NULL
		  AND NOT EXISTS (SELECT 1 FROM deployment_routes WHERE deployment_id=d.id)
	`, id, state, fixture.projectID, fixture.repositoryID).Scan(&deploymentID)
	if err != nil {
		t.Fatal("missing or incorrectly published interrupted deployment")
	}
	names, code, err := engineTestPodmanCommand(ctx, podman, storage, "ps", "--all", "--filter", "label="+operationWorkerDeployPodmanOperationLabel+"="+id, "--format", "{{.Names}}")
	want := ""
	if phase == "after" {
		want = operationWorkerDeployPodmanContainerName(deploymentID)
	}
	if err != nil || code != 0 || names != want {
		t.Fatalf("unexpected runtime inventory for %s-run interruption", phase)
	}
}
