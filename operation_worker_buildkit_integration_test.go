package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOperationWorkerBuildKitRootlessIntegration(t *testing.T) {
	if os.Getenv("NEXVARIN_BUILDKIT_INTEGRATION") != "1" {
		t.Skip("rootless BuildKit integration is not enabled")
	}

	buildctlPath := strings.TrimSpace(
		os.Getenv("NEXVARIN_BUILDKIT_PATH"),
	)
	if buildctlPath == "" {
		t.Fatal("NEXVARIN_BUILDKIT_PATH is required")
	}

	address, err := validateOperationWorkerBuildkitAddress(
		os.Getenv("NEXVARIN_BUILDKIT_ADDRESS"),
	)
	if err != nil {
		t.Fatalf("validate BuildKit address: %v", err)
	}

	sourceDirectory := t.TempDir()

	dockerfile := []byte(
		"FROM scratch\n" +
			"COPY payload /payload\n",
	)

	if err := os.WriteFile(
		filepath.Join(sourceDirectory, "Dockerfile"),
		dockerfile,
		0o600,
	); err != nil {
		t.Fatalf("write integration Dockerfile: %v", err)
	}

	if err := os.WriteFile(
		filepath.Join(sourceDirectory, "payload"),
		[]byte("NEXVARIN rootless BuildKit integration\n"),
		0o600,
	); err != nil {
		t.Fatalf("write integration payload: %v", err)
	}

	outputPath := filepath.Join(
		t.TempDir(),
		"rootless-build.oci.tar",
	)

	imageReference, err := operationWorkerBuildImageReference(
		"00000000-0000-4000-8000-000000000001",
	)
	if err != nil {
		t.Fatalf("prepare integration image reference: %v", err)
	}

	err = runOperationWorkerBuildKitNamed(
		context.Background(),
		buildctlPath,
		address,
		sourceDirectory,
		outputPath,
		4*time.Minute,
		imageReference,
	)
	if err != nil {
		t.Fatalf("execute rootless BuildKit integration build: %v", err)
	}

	metadata, err := inspectOperationWorkerOCIArchive(outputPath)
	if err != nil {
		t.Fatalf("validate exported OCI archive: %v", err)
	}

	if metadata.ArchiveDigest == "" {
		t.Fatal("OCI archive digest is empty")
	}

	if metadata.IndexDigest == "" {
		t.Fatal("OCI index digest is empty")
	}

	if metadata.Size <= 0 {
		t.Fatalf("OCI archive size = %d, want a positive size", metadata.Size)
	}

	t.Logf(
		"Rootless BuildKit integration succeeded: archive=%s index=%s size=%d",
		metadata.ArchiveDigest,
		metadata.IndexDigest,
		metadata.Size,
	)
}
