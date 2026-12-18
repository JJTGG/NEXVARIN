package main

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	operationWorkerSourceCheckoutTimeout = 2 * time.Minute
	operationWorkerGitCAFileLimit        = 1 << 20
)

// operationWorkerGitCA contains only certificates validated at worker startup.
// The operator must protect the configured path and its parent directories.
type operationWorkerGitCA []byte

// loadOperationWorkerGitCA is optional. An empty configuration leaves Git's
// normal TLS trust in place. Never pass the original operator-owned file to
// Git: snapshot the validated certificates to avoid later file replacement.
func loadOperationWorkerGitCA(path string) (operationWorkerGitCA, error) {
	if path == "" {
		return nil, nil
	}
	if !filepath.IsAbs(path) {
		return nil, errors.New("Git CA file must use an absolute path")
	}

	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o022 != 0 {
		return nil, errors.New("Git CA file must be a readable regular file without group or other write permission")
	}
	if info.Size() <= 0 || info.Size() > operationWorkerGitCAFileLimit {
		return nil, errors.New("Git CA file has an invalid size")
	}

	file, err := os.Open(path)
	if err != nil {
		return nil, errors.New("could not open Git CA file")
	}
	defer file.Close()

	openedInfo, err := file.Stat()
	if err != nil || !os.SameFile(info, openedInfo) ||
		!openedInfo.Mode().IsRegular() || openedInfo.Mode().Perm()&0o022 != 0 {
		return nil, errors.New("Git CA file changed during validation")
	}

	data, err := io.ReadAll(io.LimitReader(file, operationWorkerGitCAFileLimit+1))
	if err != nil || len(data) == 0 || len(data) > operationWorkerGitCAFileLimit {
		return nil, errors.New("could not read a bounded Git CA file")
	}

	var validated operationWorkerGitCA
	for rest := bytes.TrimSpace(data); len(rest) != 0; {
		if !bytes.HasPrefix(rest, []byte("-----BEGIN CERTIFICATE-----")) {
			return nil, errors.New("Git CA file must contain only PEM certificates")
		}
		endMarker := []byte("-----END CERTIFICATE-----")
		end := bytes.Index(rest, endMarker)
		if end < 0 {
			return nil, errors.New("Git CA file contains an unterminated PEM certificate")
		}
		end += len(endMarker)
		encoded := rest[:end]
		if bytes.Count(encoded, []byte("-----BEGIN CERTIFICATE-----")) != 1 {
			return nil, errors.New("Git CA file contains an invalid PEM certificate")
		}
		block, remaining := pem.Decode(encoded)
		if block == nil || len(bytes.TrimSpace(remaining)) != 0 ||
			block.Type != "CERTIFICATE" || len(block.Headers) != 0 {
			return nil, errors.New("Git CA file contains an invalid PEM certificate")
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil || !cert.BasicConstraintsValid || !cert.IsCA ||
			(cert.KeyUsage != 0 && cert.KeyUsage&x509.KeyUsageCertSign == 0) {
			return nil, errors.New("Git CA file contains a certificate that is not a CA")
		}
		validated = append(validated, pem.EncodeToMemory(block)...)
		rest = bytes.TrimSpace(rest[end:])
	}
	if len(validated) == 0 {
		return nil, errors.New("Git CA file contains no CA certificates")
	}
	return validated, nil
}

// fetchOperationWorkerSource uses a private, short-lived CA snapshot outside
// the source tree. A failed fetch never falls back to insecure verification.
func fetchOperationWorkerSource(
	ctx context.Context,
	directory string,
	revision string,
	ca operationWorkerGitCA,
) error {
	args := []string{"fetch", "--no-tags", "--depth=1", "origin", revision}
	if len(ca) == 0 {
		_, err := runOperationWorkerSourceGit(ctx, directory, args...)
		return err
	}

	file, err := os.CreateTemp("", "nexvarin-git-ca-*.pem")
	if err != nil {
		return errors.New("could not create temporary Git CA file")
	}
	defer os.Remove(file.Name())

	if _, err := file.Write(ca); err != nil {
		_ = file.Close()
		return errors.New("could not write temporary Git CA file")
	}
	if err := file.Close(); err != nil {
		return errors.New("could not close temporary Git CA file")
	}

	_, err = runOperationWorkerSourceGitWithCA(ctx, directory, file.Name(), args...)
	return err
}

// operationWorkerSourceCheckout represents a temporary, verified checkout.
// The caller owns the directory and must clean it up when finished.
type operationWorkerSourceCheckout struct {
	directory string
	revision  string
}

// Directory returns the working directory containing the checked-out source.
func (checkout operationWorkerSourceCheckout) Directory() string {
	return checkout.directory
}

// Revision returns the verified Git commit identifier.
func (checkout operationWorkerSourceCheckout) Revision() string {
	return checkout.revision
}

// Cleanup removes the temporary checkout and its Git metadata.
func (checkout operationWorkerSourceCheckout) Cleanup() error {
	if checkout.directory == "" {
		return nil
	}

	if err := os.RemoveAll(checkout.directory); err != nil {
		return fmt.Errorf("remove temporary source checkout: %w", err)
	}

	return nil
}

// checkoutOperationWorkerSource retrieves the exact requested commit from
// a previously validated, registered repository.
//
// This initial implementation supports unauthenticated HTTPS Git access.
// It is intended for operator-controlled repositories, not arbitrary
// untrusted customer repositories. Network-level egress restrictions,
// resource isolation, and private-repository credentials are separate
// requirements before broader use.
func checkoutOperationWorkerSource(
	ctx context.Context,
	source operationWorkerSource,
	revision string,
) (operationWorkerSourceCheckout, error) {
	return checkoutOperationWorkerSourceWithCA(ctx, source, revision, nil)
}

func checkoutOperationWorkerSourceWithCA(
	ctx context.Context,
	source operationWorkerSource,
	revision string,
	ca operationWorkerGitCA,
) (operationWorkerSourceCheckout, error) {
	if ctx == nil {
		return operationWorkerSourceCheckout{}, errors.New(
			"source checkout context is required",
		)
	}

	if !isValidGitRevision(revision) {
		return operationWorkerSourceCheckout{}, errors.New(
			"source revision must be a 40- or 64-character lowercase hexadecimal identifier",
		)
	}

	switch source.Provider {
	case "github", "gitlab", "generic_git":
		// Supported registered provider types.
	default:
		return operationWorkerSourceCheckout{}, errors.New(
			"source provider is not supported",
		)
	}

	canonicalURL, err := validateOperationWorkerSourceURL(
		source.CanonicalURL,
	)
	if err != nil {
		return operationWorkerSourceCheckout{}, err
	}

	checkoutContext, cancel := context.WithTimeout(
		ctx,
		operationWorkerSourceCheckoutTimeout,
	)
	defer cancel()

	directory, err := os.MkdirTemp("", "nexvarin-source-")
	if err != nil {
		return operationWorkerSourceCheckout{}, fmt.Errorf(
			"create temporary source directory: %w",
			err,
		)
	}

	checkout := operationWorkerSourceCheckout{
		directory: directory,
		revision:  revision,
	}

	cleanupOnError := func(cause error) (
		operationWorkerSourceCheckout,
		error,
	) {
		if cleanupErr := checkout.Cleanup(); cleanupErr != nil {
			return operationWorkerSourceCheckout{}, errors.Join(
				cause,
				cleanupErr,
			)
		}

		return operationWorkerSourceCheckout{}, cause
	}

	// Git uses SHA-1 by default. Initialize SHA-256 repositories explicitly
	// when the requested revision uses a 64-character object identifier.
	initArgs := []string{"init", "--quiet"}
	if len(revision) == 64 {
		initArgs = append(initArgs, "--object-format=sha256")
	}

	if _, err := runOperationWorkerSourceGit(
		checkoutContext,
		directory,
		initArgs...,
	); err != nil {
		return cleanupOnError(fmt.Errorf(
			"initialize temporary Git repository: %w",
			err,
		))
	}

	if _, err := runOperationWorkerSourceGit(
		checkoutContext,
		directory,
		"remote",
		"add",
		"origin",
		canonicalURL,
	); err != nil {
		return cleanupOnError(fmt.Errorf(
			"configure source repository: %w",
			err,
		))
	}

	// Fetch only the requested commit and omit tags. No shell is used, and
	// the revision is validated before being passed to Git.
	if err := fetchOperationWorkerSource(
		checkoutContext,
		directory,
		revision,
		ca,
	); err != nil {
		return cleanupOnError(fmt.Errorf(
			"fetch requested source revision: %w",
			err,
		))
	}

	if _, err := runOperationWorkerSourceGit(
		checkoutContext,
		directory,
		"checkout",
		"--quiet",
		"--detach",
		"--force",
		"FETCH_HEAD",
	); err != nil {
		return cleanupOnError(fmt.Errorf(
			"check out requested source revision: %w",
			err,
		))
	}

	output, err := runOperationWorkerSourceGit(
		checkoutContext,
		directory,
		"rev-parse",
		"--verify",
		"HEAD",
	)
	if err != nil {
		return cleanupOnError(fmt.Errorf(
			"verify checked-out source revision: %w",
			err,
		))
	}

	actualRevision := strings.TrimSpace(string(output))
	if actualRevision != revision {
		return cleanupOnError(errors.New(
			"checked-out Git revision does not match the requested revision",
		))
	}

	return checkout, nil
}

// runOperationWorkerSourceGit invokes Git without a shell, disables system
// and user configuration, prevents interactive credential prompts, disables
// hooks, and restricts Git transport protocols to HTTPS.
//
// These controls reduce accidental execution and configuration surprises;
// they do not replace OS-level network isolation or a build sandbox.
func runOperationWorkerSourceGit(
	ctx context.Context,
	directory string,
	args ...string,
) ([]byte, error) {
	return runOperationWorkerSourceGitWithCA(ctx, directory, "", args...)
}

func runOperationWorkerSourceGitWithCA(
	ctx context.Context,
	directory string,
	caFile string,
	args ...string,
) ([]byte, error) {
	if ctx == nil {
		return nil, errors.New("Git command context is required")
	}
	if strings.TrimSpace(directory) == "" {
		return nil, errors.New("Git working directory is required")
	}
	if len(args) == 0 {
		return nil, errors.New("Git command is required")
	}

	commandArgs := []string{
		"-C",
		directory,
		"-c",
		"core.hooksPath=" + os.DevNull,
		"-c",
		"protocol.file.allow=never",
	}
	if args[0] == "fetch" {
		commandArgs = append(commandArgs, "-c", "http.sslVerify=true")
	}
	if caFile != "" {
		if args[0] != "fetch" || !filepath.IsAbs(caFile) {
			return nil, errors.New("Git CA can only be configured for an HTTPS fetch")
		}
		commandArgs = append(commandArgs, "-c", "http.sslCAInfo="+caFile)
	}
	commandArgs = append(commandArgs, args...)

	command := exec.CommandContext(
		ctx,
		"git",
		commandArgs...,
	)

	// Deliberately do not inherit arbitrary system or user Git settings.
	// The temporary directory also serves as an isolated HOME directory.
	command.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + directory,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=" + os.DevNull,
		"GIT_LFS_SKIP_SMUDGE=1",
		"GIT_ALLOW_PROTOCOL=https",
		"GIT_NO_REPLACE_OBJECTS=1",
		"LC_ALL=C",
	}

	var stdout bytes.Buffer

	command.Stdout = &stdout
	command.Stderr = io.Discard

	if err := command.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf(
				"Git %s interrupted: %w",
				args[0],
				ctx.Err(),
			)
		}

		return nil, fmt.Errorf(
			"Git %s failed: %w",
			args[0],
			err,
		)
	}

	return stdout.Bytes(), nil
}
