package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestDeploymentReadCursorScope(t *testing.T) {
	c := deploymentReadCursor{"project", "repo", "op", "12345678-1234-1234-1234-123456789abc", time.Now().UTC()}
	encoded := encodeDeploymentReadCursor(c)
	if _, err := decodeDeploymentReadCursor(encoded, "project", "repo", "op"); err != nil {
		t.Fatal(err)
	}
	for _, scope := range [][3]string{{"other", "repo", "op"}, {"project", "other", "op"}, {"project", "repo", "other"}} {
		if _, err := decodeDeploymentReadCursor(encoded, scope[0], scope[1], scope[2]); err == nil {
			t.Fatal("accepted foreign cursor")
		}
	}
}
func TestRepositoryReadHTTP(t *testing.T) {
	f := newOperationStoreTestFixture(t)
	ctx := context.Background()
	t.Cleanup(func() {
		if _, err := f.pool.Exec(context.Background(), "DELETE FROM deployment_routes WHERE project_id=$1::uuid", f.projectID); err != nil {
			t.Error(err)
		}
	})
	build := createArtifactListTestBuild(t, f)
	at := time.Now().UTC().Truncate(time.Second)
	artifact := insertArtifactListTestArtifact(t, f, build, "a", "verified", "localhost/test:latest", at)
	pending := insertArtifactListTestArtifact(t, f, build, "b", "pending", "localhost/test:latest", at)
	ids := []string{}
	for range 2 {
		var id string
		err := f.pool.QueryRow(ctx, `INSERT INTO deployments(project_id,repository_id,artifact_id,created_by_subject,created_at,runtime_instance_ref,preview_address) VALUES($1,$2,$3,$4,$5,'private-runtime','private-address') RETURNING id::text`, f.projectID, f.repositoryID, artifact, f.requestedBy, at).Scan(&id)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	_, err := f.pool.Exec(ctx, `INSERT INTO deployment_routes(project_id,repository_id,deployment_id,hostname,desired_generation,observed_generation,last_error_code) VALUES($1,$2,$3,$4,9007199254740993,9007199254740992,'private-code')`, f.projectID, f.repositoryID, ids[0], ids[0]+".example.com")
	if err != nil {
		t.Fatal(err)
	}
	prefix := "/v1/projects/" + f.projectID + "/repositories/" + f.repositoryID
	serve := func(subject, path, token string, want int) *httptest.ResponseRecorder {
		t.Helper()
		h := newHTTPHandler(f.pool, &operationHTTPTestAuthenticator{principal: operationHTTPPrincipal{Subject: subject}}, nil)
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s: got %d want %d: %s", path, w.Code, want, w.Body.String())
		}
		return w
	}
	get := func(path string, want int) *httptest.ResponseRecorder {
		return serve(f.requestedBy, prefix+path, "test-token", want)
	}
	get("/artifacts/"+artifact, 200)
	get("/artifacts/"+pending, 404)
	w := get("/deployments/"+ids[0], 200)
	var d deploymentRead
	if json.Unmarshal(w.Body.Bytes(), &d) != nil || d.Route == nil || d.Route.DesiredGeneration != "9007199254740993" || d.Route.LinkEligible || d.Route.LastErrorCode == nil || *d.Route.LastErrorCode != "unknown" {
		t.Fatalf("invalid deployment: %s", w.Body)
	}
	if strings.Contains(w.Body.String(), "private-") {
		t.Fatal("private fields leaked")
	}
	if json.Unmarshal(get("/deployments/"+ids[1], 200).Body.Bytes(), &d) != nil || d.Route != nil {
		t.Fatal("expected absent route")
	}
	var page deploymentReadPage
	if json.Unmarshal(get("/deployments?limit=1", 200).Body.Bytes(), &page) != nil || len(page.Items) != 1 || page.NextCursor == nil {
		t.Fatal("page missing")
	}
	first := page.Items[0].ID
	cursor := url.QueryEscape(*page.NextCursor)
	if json.Unmarshal(get("/deployments?limit=1&cursor="+cursor, 200).Body.Bytes(), &page) != nil || len(page.Items) != 1 || page.Items[0].ID == first || page.NextCursor != nil {
		t.Fatal("invalid second page")
	}
	get("/deployments?cursor="+cursor+"&operationId="+build, 422)
	get("/deployments?limit=1&limit=2", 422)
	get("/deployments?operationId="+build, 200)
	serve("other-owner", prefix+"/deployments/"+ids[0], "test-token", 404)
	serve(f.requestedBy, prefix+"/deployments", "", 401)
}
