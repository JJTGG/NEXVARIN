-- Disposable test database rows for read-contract acceptance, not evidence
-- of actual builds or runtime verification. Never apply to production.
INSERT INTO projects (id, slug, name, owner_subject)
VALUES ('10000000-0000-4000-8000-000000000001','console-fixture','Acceptance project','console-fixture');

INSERT INTO repositories (id, project_id, provider, canonical_url, display_name)
VALUES ('20000000-0000-4000-8000-000000000001','10000000-0000-4000-8000-000000000001','generic_git','https://fixture.invalid/repo.git','Acceptance repository');

INSERT INTO operations (id,project_id,repository_id,operation_type,status,requested_by,idempotency_scope,idempotency_key,request_fingerprint,source_revision,finished_at,created_at)
VALUES ('30000000-0000-4000-8000-000000000001','10000000-0000-4000-8000-000000000001','20000000-0000-4000-8000-000000000001','build','succeeded','console-fixture','fixture','build',repeat('a',64),repeat('a',40),now(),now()-interval '1 minute'),
       ('30000000-0000-4000-8000-000000000002','10000000-0000-4000-8000-000000000001','20000000-0000-4000-8000-000000000001','deploy','needs_reconciliation','console-fixture','fixture','deploy',repeat('b',64),NULL,NULL,now());

INSERT INTO artifacts (id,project_id,repository_id,build_operation_id,source_revision,artifact_reference,content_digest,verification_status,verified_at)
VALUES ('40000000-0000-4000-8000-000000000001','10000000-0000-4000-8000-000000000001','20000000-0000-4000-8000-000000000001','30000000-0000-4000-8000-000000000001',repeat('a',40),'oci://fixture.invalid/image','sha256:'||repeat('b',64),'verified',now());

INSERT INTO deployments (id,project_id,repository_id,artifact_id,last_operation_id,created_by_subject,observed_state)
VALUES ('50000000-0000-4000-8000-000000000001','10000000-0000-4000-8000-000000000001','20000000-0000-4000-8000-000000000001','40000000-0000-4000-8000-000000000001','30000000-0000-4000-8000-000000000002','console-fixture','needs_reconciliation');
INSERT INTO deployment_routes (id,project_id,repository_id,deployment_id,hostname,desired_generation,observed_generation)
VALUES ('60000000-0000-4000-8000-000000000001','10000000-0000-4000-8000-000000000001','20000000-0000-4000-8000-000000000001','50000000-0000-4000-8000-000000000001','fixture.example.invalid',9007199254740993,9007199254740992);
