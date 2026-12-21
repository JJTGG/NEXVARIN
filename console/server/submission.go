package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"time"
)

func (a *app) csrf(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s, ok := a.sessions.get(cookieToken(r))
		if !ok {
			problem(w, 401, "session_required", "Sign in required")
			return
		}
		v := r.Header.Values("X-CSRF-Token")
		if !a.sameOrigin(r) || len(v) != 1 || subtle.ConstantTimeCompare([]byte(v[0]), []byte(s.csrf)) != 1 {
			problem(w, 403, "csrf_rejected", "Request verification failed")
			return
		}
		next(w, r)
	}
}

// Accept only a flat object with exact unique keys. No null, duplicate
// keys, case aliases, trailing values or unrecognized operation types.
func readIntent(w http.ResponseWriter, r *http.Request) (any, error) {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/json" || r.URL.RawQuery != "" {
		return nil, errors.New("invalid request")
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	t, err := d.Token()
	if err != nil || t != json.Delim('{') {
		return nil, errors.New("invalid object")
	}
	fields := map[string]json.RawMessage{}
	for d.More() {
		k, err := d.Token()
		if err != nil {
			return nil, err
		}
		name, ok := k.(string)
		if !ok || fields[name] != nil || len(fields) >= 3 {
			return nil, errors.New("duplicate or unknown field")
		}
		var value json.RawMessage
		if err = d.Decode(&value); err != nil {
			return nil, err
		}
		fields[name] = value
	}
	t, err = d.Token()
	if err != nil || t != json.Delim('}') {
		return nil, errors.New("invalid object")
	}
	if _, err = d.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("trailing input")
	}
	str := func(k string) string {
		var v string
		if json.Unmarshal(fields[k], &v) != nil {
			return ""
		}
		return v
	}
	switch str("operationType") {
	case "build":
		revision := str("sourceRevision")
		if len(fields) == 2 && revisionPattern.MatchString(revision) {
			return BuildRequest{"build", revision}, nil
		}
	case "deploy":
		id := str("artifactId")
		port, err := strconv.Atoi(string(fields["applicationPort"]))
		if len(fields) == 3 && uuidPattern.MatchString(id) && err == nil && port >= 1 && port <= 65535 {
			return DeployRequest{"deploy", id, port}, nil
		}
	}
	return nil, errors.New("invalid operation intent")
}

func (a *app) submitOperation(w http.ResponseWriter, r *http.Request) {
	keys := r.Header.Values("Idempotency-Key")
	if len(keys) != 1 || !validSubmissionKey(keys[0]) {
		problem(w, 400, "invalid_idempotency_key", "Invalid idempotency key")
		return
	}
	intent, err := readIntent(w, r)
	if err != nil {
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			problem(w, 413, "request_too_large", "Request too large")
			return
		}
		problem(w, 422, "invalid_request", "Invalid build or deployment intent")
		return
	}
	// UI checks deployment eligibility before offering confirmation. Do not
	// re-run mutable discovery here: Engine resolves existing keys first and
	// transactionally enforces verified artifact scope for new operations.
	// Its worker independently enforces artifact/build/runtime eligibility.
	out, err := a.engine.submit(r.Context(), keys[0], intent)
	if err != nil {
		var p engineProblem
		if errors.As(err, &p) {
			switch p.status {
			case 400, 413, 422:
				problem(w, p.status, "invalid_request", "Engine rejected the intent")
				return
			case 404:
				problem(w, 404, "not_found", "Resource not found")
				return
			case 409:
				problem(w, 409, "intent_conflict", "Intent conflicts or scope is inactive")
				return
			case 429:
				w.Header().Set("Retry-After", "5")
				problem(w, 429, "rate_limited", "Wait before recovering the same intent")
				return
			}
		}
		// A 5xx, malformed success, auth/transport failure may follow acceptance.
		problem(w, 503, "acceptance_unknown", "Acceptance could not be confirmed; recover using the same intent and key")
		return
	}
	status := 202
	if out.Replayed {
		status = 200
	}
	w.Header().Set("Idempotency-Replayed", strconv.FormatBool(out.Replayed))
	writeJSON(w, status, out.Operation)
}

// Bounded verified-list discovery for the dev UI; not the proposed Engine
// exact artifact resource. Never treat a scan limit as proof of absence.
func (a *app) deploymentEligibility(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !uuidPattern.MatchString(id) || r.URL.RawQuery != "" {
		problem(w, 404, "not_found", "Resource not found")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	cursor := ""
	seen := map[string]bool{}
	for range 5 {
		page, err := a.engine.artifacts(ctx, 100, cursor)
		if err != nil {
			engineError(w, err)
			return
		}
		for _, artifact := range page.Items {
			if artifact.ID != id {
				continue
			}
			build, err := a.engine.operation(ctx, artifact.BuildOperationID)
			if err != nil {
				engineError(w, err)
				return
			}
			if build.OperationType != "build" || build.Status != "succeeded" || build.SourceRevision == nil || *build.SourceRevision != artifact.SourceRevision {
				problem(w, 409, "artifact_ineligible", "Verified artifact's associated build is not confirmed succeeded")
				return
			}
			writeJSON(w, 200, artifact)
			return
		}
		if page.NextCursor == nil {
			problem(w, 404, "not_found", "Resource not found")
			return
		}
		cursor = *page.NextCursor
		if seen[cursor] {
			break
		}
		seen[cursor] = true
	}
	problem(w, 503, "eligibility_unavailable", "Artifact eligibility could not be established within the discovery bound")
}
