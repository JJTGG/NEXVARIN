package main

import (
	"net/http"
	"strings"
	"testing"
)

func TestDeploymentReadBoundary(t *testing.T) {
	d := map[string]any{"id": operationID, "projectId": testScope.ProjectID, "repositoryId": testScope.RepositoryID, "environment": "preview", "desiredState": "active", "observedState": "ready", "createdAt": testDate, "updatedAt": testDate, "runtimeInstanceRef": "private-runtime", "route": map[string]any{"id": artifactID, "hostname": "fixture.example.invalid", "desiredState": "active", "observedState": "active", "desiredGeneration": "9007199254740993", "observedGeneration": "9007199254740993", "linkEligible": true, "lastErrorCode": "private-code"}}
	a := appFixture(t, func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, d) })
	c, _ := loginFixture(t, a)
	w := req(a, "GET", apiRepoPath()+"/deployments/"+operationID, "", c, "", "")
	if w.Code != 200 || strings.Contains(w.Body.String(), "private-") || !strings.Contains(w.Body.String(), `"linkEligible":false`) || !strings.Contains(w.Body.String(), `"desiredGeneration":"9007199254740993"`) {
		t.Fatalf("boundary: %d %s", w.Code, w.Body)
	}
	d["repositoryId"] = anotherID
	w = req(a, "GET", apiRepoPath()+"/deployments/"+operationID, "", c, "", "")
	if w.Code != 503 {
		t.Fatalf("foreign scope: %d", w.Code)
	}
}
