package main

import (
	"context"
	"encoding/json"
	"io"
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
	var originalInstance string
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
		if phase == "after" {
			originalInstance, status, err = engineTestPodmanCommand(ctx, podman, storage, "ps", "--all", "--no-trunc", "--filter", "label="+operationWorkerDeployPodmanOperationLabel+"="+op.ID, "--format", "{{.ID}}")
			if err != nil || status != 0 || originalInstance == "" {
				t.Fatal("could not record original runtime instance")
			}
		}
	}
	// The replacement worker is denied any mutating Podman command. An
	// adoption must succeed exclusively through runtime observation.
	root := t.TempDir()
	wrapper := filepath.Join(root, "podman")
	if err := os.WriteFile(wrapper, []byte(`#!/bin/sh
case "$1" in
  info|container|port) exec "$NX_REAL_PODMAN" "$@" ;;
  *) touch "$NX_GATE/mutation"; exit 1 ;;
esac
`), 0700); err != nil {
		t.Fatal(err)
	}
	recoveryEnv := append([]string(nil), env...)
	for i, entry := range recoveryEnv {
		if strings.HasPrefix(entry, "NEXVARIN_PODMAN_PATH=") {
			recoveryEnv[i] = "NEXVARIN_PODMAN_PATH=" + wrapper
		}
	}
	recoveryEnv = append(recoveryEnv, "NX_GATE="+root, "NX_REAL_PODMAN="+podman)
	engine.worker = startEngineTestProcess(t, "worker", binary, recoveryEnv)
	engine.worker.waitForStartup(t, ctx, "operation worker starting")
	for phase, id := range ids {
		for {
			engine.worker.assertAlive(t)
			status, _, data, err := engine.api.request(ctx, http.MethodGet, "/v1/operations/"+id, true, "", nil)
			var op operationRecord
			if err != nil || status != http.StatusOK || json.Unmarshal(data, &op) != nil || op.ID != id || op.AttemptCount != 1 {
				t.Fatal("crash recovery changed operation identity or attempt count")
			}
			if phase == "before" && op.Status == operationStatusNeedsReconciliation && op.ErrorCode != nil && *op.ErrorCode == "worker_lease_expired" {
				break
			}
			if phase == "after" && op.Status == operationStatusSucceeded && op.ErrorCode == nil && op.FinishedAt != nil {
				break
			}
			if op.Status != operationStatusRunning && op.Status != operationStatusNeedsReconciliation {
				t.Fatal("unexpected operation outcome during lease expiry")
			}
			select {
			case <-ctx.Done():
				t.Fatalf("interrupted operation did not reach expected %s-run outcome", phase)
			case <-time.After(time.Second):
			}
		}
		status, headers, data, err := engine.api.request(ctx, http.MethodPost, path, true, "crash-"+phase, body)
		var replay operationRecord
		if err != nil || status != http.StatusOK || headers.Get("Idempotency-Replayed") != "true" || json.Unmarshal(data, &replay) != nil || replay.ID != id {
			t.Fatal("crash fixture replay created a new operation")
		}
		if phase == "before" {
			assertCrashInventory(t, ctx, fixture, podman, storage, id, phase, "needs_reconciliation")
			continue
		}
		var deploymentID, instance, upstream string
		if err := fixture.pool.QueryRow(ctx, `
			SELECT d.id::text, d.runtime_instance_ref, d.upstream_address
			FROM deployments d JOIN operations o ON d.last_operation_id=o.id
			WHERE o.id=$1::uuid AND o.status='succeeded' AND o.attempt_count=1
			  AND d.artifact_id=$2::uuid AND d.observed_state='ready'
			  AND o.lease_owner IS NULL AND o.lease_expires_at IS NULL
		`, id, artifact.ID).Scan(&deploymentID, &instance, &upstream); err != nil || instance != originalInstance || !validOperationWorkerDeployUpstreamAddress(upstream) {
			t.Fatal("reconciliation did not adopt the original verified instance")
		}
		var events int
		if err := fixture.pool.QueryRow(ctx, `
			SELECT count(*) FROM operation_events
			WHERE operation_id=$1::uuid AND event_type='operation.succeeded'
			  AND from_status='needs_reconciliation' AND to_status='succeeded'
			  AND details->>'reconciled'='true'
		`, id).Scan(&events); err != nil || events != 1 {
			t.Fatal("missing unique adoption history event")
		}
		names, code, err := engineTestPodmanCommand(ctx, podman, storage, "ps", "--all", "--filter", "label="+operationWorkerDeployPodmanOperationLabel+"="+id, "--format", "{{.Names}}")
		if err != nil || code != 0 || names != operationWorkerDeployPodmanContainerName(deploymentID) {
			t.Fatal("reconciliation changed runtime inventory")
		}
		hostname := "d-" + strings.ReplaceAll(deploymentID, "-", "") + ".preview.example.test"
		for {
			var active bool
			err := fixture.pool.QueryRow(ctx, `
				SELECT EXISTS (
				    SELECT 1 FROM deployment_routes r JOIN deployments d ON r.deployment_id=d.id
				    WHERE d.id=$1::uuid AND d.preview_address=$2 AND r.hostname=$2
				      AND r.observed_state='active' AND r.observed_generation=r.desired_generation
				)
			`, deploymentID, hostname).Scan(&active)
			if err != nil {
				t.Fatal(err)
			}
			if active {
				break
			}
			select {
			case <-ctx.Done():
				t.Fatal("adopted deployment preview did not converge")
			case <-time.After(250 * time.Millisecond):
			}
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+engine.caddy.listenAddress+"/", nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Host = hostname
		client := &http.Client{Timeout: 5 * time.Second}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(io.LimitReader(response.Body, 1024))
		response.Body.Close()
		if err != nil || response.StatusCode != http.StatusOK || string(content) != controlledGitFixtureResponse {
			t.Fatal("adopted deployment did not serve its preview")
		}
	}
	if _, err := os.Stat(filepath.Join(root, "mutation")); !os.IsNotExist(err) {
		t.Fatal("replacement worker attempted a mutating Podman command")
	}
	t.Log("verified automatic adoption after real Podman run; absent instance stayed unresolved without replay")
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
