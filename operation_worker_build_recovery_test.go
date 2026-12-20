package main

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestInterruptedBuildPublicationIntegration(t *testing.T) {
	for _, scenario := range []string{"pending", "verified", "missing", "corrupt", "rollback", "fingerprint", "cancel"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			fixture := newOperationStoreTestFixture(t)
			artifact, root := prepareOperationWorkerDeployExecutorTestArtifact(t, fixture, insertDeployArtifactForTest(t, fixture, "verified"))
			id := artifact.BuildOperationID
			claim, err := claimOperation(ctx, fixture.pool, id, "original", time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			if scenario != "verified" {
				if _, err := fixture.pool.Exec(ctx, "UPDATE artifacts SET verification_status='pending', verified_at=NULL WHERE id=$1::uuid", artifact.ID); err != nil {
					t.Fatal(err)
				}
			}
			switch scenario {
			case "missing":
				err = os.Remove(artifact.ArtifactReference)
			case "corrupt":
				err = os.WriteFile(artifact.ArtifactReference, []byte("partial"), 0600)
			case "fingerprint":
				_, err = fixture.pool.Exec(ctx, "UPDATE operations SET request_fingerprint=repeat('0',64) WHERE id=$1::uuid", id)
			case "cancel":
				_, err = fixture.pool.Exec(ctx, "UPDATE operations SET status='cancel_requested' WHERE id=$1::uuid", id)
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := fixture.pool.Exec(ctx, "UPDATE operations SET lease_expires_at=clock_timestamp()-interval '1 second' WHERE id=$1::uuid", id); err != nil {
				t.Fatal(err)
			}
			worker := operationWorkerRunner{Pool: fixture.pool, WorkerID: "replacement", ArtifactDirectory: root}
			if err := worker.recoverExpiredLeases(ctx); err != nil {
				t.Fatal(err)
			}
			if scenario == "rollback" {
				installOperationOutcomeHistoryFailureTrigger(t, fixture)
			}
			for i := 0; i < 2; i++ {
				if err := worker.reconcileBuild(ctx); (err != nil) != (scenario == "rollback") {
					t.Fatalf("unexpected recovery result: %v", err)
				}
			}
			if _, err := completeOperation(ctx, fixture.pool, id, claim.LeaseOwner); err == nil {
				t.Fatal("stale owner completed operation")
			}
			var state, verification string
			var attempts, events int
			err = fixture.pool.QueryRow(ctx, `
				SELECT o.status, a.verification_status, o.attempt_count,
				       (SELECT count(*) FROM operation_events e WHERE e.operation_id=o.id
				          AND e.event_type='operation.succeeded' AND e.details->>'artifactId'=a.id::text)
				FROM operations o JOIN artifacts a ON a.build_operation_id=o.id
				WHERE o.id=$1::uuid AND a.id=$2::uuid AND o.lease_owner IS NULL
			`, id, artifact.ID).Scan(&state, &verification, &attempts, &events)
			if err != nil || attempts != 1 {
				t.Fatalf("lost original attempt: %v", err)
			}
			if scenario == "pending" || scenario == "verified" {
				if state != "succeeded" || verification != "verified" || events != 1 {
					t.Fatal("verified archive did not converge exactly once")
				}
			} else if state != "needs_reconciliation" || verification != "pending" || events != 0 {
				t.Fatal("unsafe or incomplete recovery committed")
			}
		})
	}
}
