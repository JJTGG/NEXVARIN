package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func installFakeOperationWorkerGit(
	t *testing.T,
	actualRevision string,
	failCommand string,
) string {
	t.Helper()

	binDirectory := t.TempDir()
	logPath := filepath.Join(binDirectory, "git-calls.log")
	gitPath := filepath.Join(binDirectory, "git")

	script := "#!/bin/sh\nset -eu\n"
	script += "printf '%s\\n' \"$*\" >> " + shellQuote(logPath) + "\n"

	script += `
# A custom CA must be readable during fetch and still verify TLS.
[ "${GIT_SSL_NO_VERIFY+x}" != x ]
[ "${GIT_SSL_CAINFO+x}" != x ]
[ "${GIT_CONFIG_COUNT+x}" != x ]
for arg in "$@"; do
	case "$arg" in
	http.sslCAInfo=*)
		ca="${arg#http.sslCAInfo=}"
		[ -r "$ca" ]
		IFS= read -r first < "$ca"
		[ "$first" = "-----BEGIN CERTIFICATE-----" ]
		;;
	esac
done
`

	if failCommand == "fetch" {
		script += `
case "$*" in
	*" fetch --no-tags --depth=1 origin "*) exit 23 ;;
esac
`
	}

	script += `
case "$*" in
	*" rev-parse --verify HEAD"*)
		printf '%s\n' ` + shellQuote(actualRevision) + `
		;;
esac

exit 0
`

	if err := os.WriteFile(gitPath, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake Git executable: %v", err)
	}

	// The production helper invokes Git through PATH. The fake executable
	// records the requested arguments without accessing a network.
	t.Setenv("PATH", binDirectory)

	return logPath
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func readFakeOperationWorkerGitLog(t *testing.T, path string) string {
	t.Helper()

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fake Git log: %v", err)
	}

	return string(content)
}

func temporaryDirectoryFromGitLog(t *testing.T, log string) string {
	t.Helper()

	firstLine := strings.SplitN(strings.TrimSpace(log), "\n", 2)[0]
	if !strings.HasPrefix(firstLine, "-C ") {
		t.Fatalf("unexpected first Git invocation: %q", firstLine)
	}

	arguments := strings.TrimPrefix(firstLine, "-C ")
	index := strings.Index(arguments, " -c ")
	if index < 0 {
		t.Fatalf("could not find Git working-directory boundary: %q", firstLine)
	}

	return arguments[:index]
}

func TestCheckoutOperationWorkerSourceVerifiesRequestedRevision(
	t *testing.T,
) {
	revision := strings.Repeat("a", 40)
	logPath := installFakeOperationWorkerGit(t, revision, "")

	checkout, err := checkoutOperationWorkerSource(
		context.Background(),
		operationWorkerSource{
			Provider:     "generic_git",
			CanonicalURL: "https://example.com/owner/repo.git",
		},
		revision,
	)
	if err != nil {
		t.Fatalf("checkout operation source: %v", err)
	}

	t.Cleanup(func() {
		if err := checkout.Cleanup(); err != nil {
			t.Errorf("clean up source checkout: %v", err)
		}
	})

	if checkout.Directory() == "" {
		t.Fatal("checkout directory is empty")
	}

	if checkout.Revision() != revision {
		t.Errorf(
			"checkout revision = %q, want %q",
			checkout.Revision(),
			revision,
		)
	}

	log := readFakeOperationWorkerGitLog(t, logPath)
	if strings.Contains(log, "http.sslCAInfo=") || !strings.Contains(log, "http.sslVerify=true") {
		t.Fatalf("unexpected TLS options without a configured CA:\n%s", log)
	}

	expectedCalls := []string{
		"init --quiet",
		"remote add origin https://example.com/owner/repo.git",
		"fetch --no-tags --depth=1 origin " + revision,
		"checkout --quiet --detach --force FETCH_HEAD",
		"rev-parse --verify HEAD",
	}

	for _, expected := range expectedCalls {
		if !strings.Contains(log, expected) {
			t.Errorf("Git log does not contain %q:\n%s", expected, log)
		}
	}

	directory := checkout.Directory()

	if err := checkout.Cleanup(); err != nil {
		t.Fatalf("clean up source checkout: %v", err)
	}

	if _, err := os.Stat(directory); !os.IsNotExist(err) {
		t.Errorf("checkout directory still exists or could not be checked: %v", err)
	}
}

func TestCheckoutOperationWorkerSourceRejectsRevisionMismatch(
	t *testing.T,
) {
	requestedRevision := strings.Repeat("a", 40)
	actualRevision := strings.Repeat("b", 40)
	logPath := installFakeOperationWorkerGit(t, actualRevision, "")

	_, err := checkoutOperationWorkerSource(
		context.Background(),
		operationWorkerSource{
			Provider:     "generic_git",
			CanonicalURL: "https://example.com/owner/repo.git",
		},
		requestedRevision,
	)
	if err == nil ||
		!strings.Contains(err.Error(), "does not match the requested revision") {
		t.Fatalf("checkout error = %v, want revision mismatch", err)
	}

	log := readFakeOperationWorkerGitLog(t, logPath)
	directory := temporaryDirectoryFromGitLog(t, log)

	if _, err := os.Stat(directory); !os.IsNotExist(err) {
		t.Errorf("failed checkout directory still exists or could not be checked: %v", err)
	}
}

func TestCheckoutOperationWorkerSourceCleansUpAfterFetchFailure(
	t *testing.T,
) {
	revision := strings.Repeat("c", 40)
	logPath := installFakeOperationWorkerGit(t, revision, "fetch")

	_, err := checkoutOperationWorkerSource(
		context.Background(),
		operationWorkerSource{
			Provider:     "generic_git",
			CanonicalURL: "https://example.com/owner/repo.git",
		},
		revision,
	)
	if err == nil || !strings.Contains(err.Error(), "fetch requested source revision") {
		t.Fatalf("checkout error = %v, want fetch failure", err)
	}

	log := readFakeOperationWorkerGitLog(t, logPath)
	directory := temporaryDirectoryFromGitLog(t, log)

	if _, err := os.Stat(directory); !os.IsNotExist(err) {
		t.Errorf("failed checkout directory still exists or could not be checked: %v", err)
	}

	if !strings.Contains(log, "fetch --no-tags --depth=1 origin "+revision) {
		t.Errorf("Git did not receive the requested revision:\n%s", log)
	}
}

func TestCheckoutOperationWorkerSourceUsesSHA256RepositoryFormat(
	t *testing.T,
) {
	revision := strings.Repeat("d", 64)
	logPath := installFakeOperationWorkerGit(t, revision, "")

	checkout, err := checkoutOperationWorkerSource(
		context.Background(),
		operationWorkerSource{
			Provider:     "generic_git",
			CanonicalURL: "https://example.com/owner/repo.git",
		},
		revision,
	)
	if err != nil {
		t.Fatalf("checkout SHA-256 revision: %v", err)
	}
	defer func() {
		if err := checkout.Cleanup(); err != nil {
			t.Errorf("clean up SHA-256 checkout: %v", err)
		}
	}()

	if checkout.Revision() != revision {
		t.Errorf("checkout revision = %q, want %q", checkout.Revision(), revision)
	}

	log := readFakeOperationWorkerGitLog(t, logPath)
	if !strings.Contains(log, "init --quiet --object-format=sha256") {
		t.Errorf("Git repository was not initialized with SHA-256 format:\n%s", log)
	}
}

func TestCheckoutOperationWorkerSourceRejectsInvalidInputs(
	t *testing.T,
) {
	tests := []struct {
		name     string
		source   operationWorkerSource
		revision string
	}{
		{
			name: "invalid revision",
			source: operationWorkerSource{
				Provider:     "generic_git",
				CanonicalURL: "https://example.com/owner/repo.git",
			},
			revision: "not-a-commit",
		},
		{
			name: "unsupported provider",
			source: operationWorkerSource{
				Provider:     "unknown",
				CanonicalURL: "https://example.com/owner/repo.git",
			},
			revision: strings.Repeat("a", 40),
		},
		{
			name: "invalid repository URL",
			source: operationWorkerSource{
				Provider:     "generic_git",
				CanonicalURL: "http://example.com/owner/repo.git",
			},
			revision: strings.Repeat("a", 40),
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// A fake executable is installed to confirm the checkout
			// helper rejects bad inputs before invoking Git.
			logPath := installFakeOperationWorkerGit(
				t,
				test.revision,
				"",
			)

			_, err := checkoutOperationWorkerSource(
				context.Background(),
				test.source,
				test.revision,
			)
			if err == nil {
				t.Fatal("expected invalid input to be rejected")
			}

			if _, logErr := os.Stat(logPath); !os.IsNotExist(logErr) {
				t.Errorf(
					"Git was invoked or its log could not be checked: %v",
					logErr,
				)
			}
		})
	}
}

func TestRunOperationWorkerSourceGitReportsMissingGit(
	t *testing.T,
) {
	emptyPath := t.TempDir()
	t.Setenv("PATH", emptyPath)

	directory := t.TempDir()
	_, err := runOperationWorkerSourceGit(
		context.Background(),
		directory,
		"version",
	)
	if err == nil {
		t.Fatal("expected an error when Git is unavailable")
	}

	if !strings.Contains(err.Error(), "git") &&
		!strings.Contains(err.Error(), "executable file") {
		t.Errorf("unexpected missing-Git error: %v", err)
	}
}

func TestOperationWorkerSourceCheckoutTestHelpers(t *testing.T) {
	if got := shellQuote("plain"); got != "'plain'" {
		t.Errorf("shellQuote(plain) = %q", got)
	}

	if got := shellQuote("it's"); got != "'it'\\''s'" {
		t.Errorf("shellQuote with apostrophe = %q", got)
	}

	if got := fmt.Sprint(strings.Repeat("a", 40)); len(got) != 40 {
		t.Errorf("unexpected revision test value length: %d", len(got))
	}
}

func writeOperationWorkerGitCATestFile(t *testing.T, isCA bool) string {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(time.Hour),
		BasicConstraintsValid: true,
		IsCA:                  isCA,
		KeyUsage:              x509.KeyUsageDigitalSignature,
	}
	if isCA {
		template.KeyUsage |= x509.KeyUsageCertSign
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "fixture ca.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{
		Type:  "CERTIFICATE",
		Bytes: der,
	}), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadOperationWorkerGitCA(t *testing.T) {
	caPath := writeOperationWorkerGitCATestFile(t, true)
	ca, err := loadOperationWorkerGitCA(caPath)
	if err != nil || len(ca) == 0 {
		t.Fatalf("load CA: %v", err)
	}
	if ca, err := loadOperationWorkerGitCA(""); err != nil || len(ca) != 0 {
		t.Fatalf("unset CA should use default trust: %v", err)
	}

	dir := t.TempDir()
	invalidPath := filepath.Join(dir, "invalid.pem")
	if err := os.WriteFile(invalidPath, []byte("not a PEM certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	oversizedPath := filepath.Join(dir, "oversized.pem")
	if err := os.WriteFile(oversizedPath, make([]byte, operationWorkerGitCAFileLimit+1), 0o600); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(dir, "symlink.pem")
	if err := os.Symlink(caPath, linkPath); err != nil {
		t.Fatal(err)
	}
	writablePath := writeOperationWorkerGitCATestFile(t, true)
	if err := os.Chmod(writablePath, 0o666); err != nil {
		t.Fatal(err)
	}
	mixedPath := filepath.Join(dir, "mixed.pem")
	if err := os.WriteFile(mixedPath, append(append([]byte(nil), ca...), []byte("-----BEGIN PRIVATE KEY-----\n")...), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{
		"relative.pem",
		filepath.Join(dir, "missing.pem"),
		dir,
		invalidPath,
		oversizedPath,
		linkPath,
		writablePath,
		mixedPath,
		writeOperationWorkerGitCATestFile(t, false),
	} {
		if _, err := loadOperationWorkerGitCA(path); err == nil {
			t.Errorf("invalid CA path %q was accepted", path)
		}
	}
}

func TestCheckoutOperationWorkerSourceScopesGitCAToFetch(t *testing.T) {
	for _, failCommand := range []string{"", "fetch"} {
		t.Run("fetch="+failCommand, func(t *testing.T) {
			revision := strings.Repeat("a", 40)
			logPath := installFakeOperationWorkerGit(t, revision, failCommand)
			t.Setenv("GIT_SSL_NO_VERIFY", "true")
			t.Setenv("GIT_SSL_CAINFO", "/unexpected.pem")
			t.Setenv("GIT_CONFIG_COUNT", "1")

			caPath := writeOperationWorkerGitCATestFile(t, true)
			ca, err := loadOperationWorkerGitCA(caPath)
			if err != nil {
				t.Fatal(err)
			}
			// The worker uses its validated snapshot, not a later replacement.
			if err := os.Remove(caPath); err != nil {
				t.Fatal(err)
			}
			checkout, err := checkoutOperationWorkerSourceWithCA(
				context.Background(),
				operationWorkerSource{
					Provider:     "generic_git",
					CanonicalURL: "https://example.com/owner/repo.git",
				},
				revision,
				ca,
			)
			if failCommand == "" {
				if err != nil {
					t.Fatalf("checkout with CA: %v", err)
				}
				defer func() {
					if err := checkout.Cleanup(); err != nil {
						t.Error(err)
					}
				}()
			} else if err == nil || !strings.Contains(err.Error(), "fetch requested source revision") {
				t.Fatalf("expected fetch failure, got %v", err)
			}

			log := readFakeOperationWorkerGitLog(t, logPath)
			if strings.Count(log, "http.sslCAInfo=") != 1 ||
				strings.Count(log, "http.sslVerify=true") != 1 ||
				strings.Contains(log, "http.sslVerify=false") ||
				strings.Contains(log, caPath) {
				t.Fatalf("unexpected TLS configuration in Git calls:\n%s", log)
			}
			_, tail, ok := strings.Cut(log, "http.sslCAInfo=")
			tempCA, _, fetch := strings.Cut(tail, " fetch --no-tags ")
			if !ok || !fetch || !filepath.IsAbs(tempCA) {
				t.Fatalf("CA was not configured solely for fetch:\n%s", log)
			}
			if strings.HasPrefix(tempCA, temporaryDirectoryFromGitLog(t, log)+string(os.PathSeparator)) {
				t.Fatal("temporary CA was written into source checkout")
			}
			if _, err := os.Stat(tempCA); !os.IsNotExist(err) {
				t.Fatalf("temporary CA was not removed: %v", err)
			}
		})
	}
}
