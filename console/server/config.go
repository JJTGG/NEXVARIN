package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
var revisionPattern = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
var digestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
var bearerPattern = regexp.MustCompile(`^[A-Za-z0-9._~+/-]+=*$`)

type Scope struct {
	ProjectID       string `json:"projectId"`
	RepositoryID    string `json:"repositoryId"`
	ProjectLabel    string `json:"projectLabel"`
	RepositoryLabel string `json:"repositoryLabel"`
}

func (s Scope) matches(p, r string) bool {
	return p == s.ProjectID && r == s.RepositoryID
}

type config struct {
	listen, origin, engineOrigin, engineToken string
	connectorSocket                           string
	scope                                     Scope
	password                                  passwordHash
}

func loopbackAddress(s string) bool {
	host, port, err := net.SplitHostPort(s)
	n, portErr := strconv.Atoi(port)
	return err == nil && host == "127.0.0.1" && portErr == nil &&
		n >= 1 && n <= 65535 && strconv.Itoa(n) == port
}

func readPrivateFile(path string, limit int64) (string, error) {
	if path == "" {
		return "", errors.New("private file path required")
	}
	before, err := os.Lstat(path)
	if err != nil || !before.Mode().IsRegular() || before.Mode().Perm()&0077 != 0 {
		return "", errors.New("private file must be regular and inaccessible to group/other")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", errors.New("cannot open private file")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || !os.SameFile(before, info) {
		return "", errors.New("private file must be regular and inaccessible to group/other")
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) > limit {
		return "", errors.New("invalid private file size")
	}
	return strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r"), nil
}

func loadConfig() (config, error) {
	var c config
	if os.Getenv("NEXVARIN_CONSOLE_DEV") != "1" {
		return c, errors.New("Console listener is restricted to explicit trusted-host development; production ingress is not implemented")
	}
	c.listen = os.Getenv("NEXVARIN_CONSOLE_LISTEN_ADDR")
	if c.listen == "" {
		c.listen = "127.0.0.1:4173"
	}
	c.connectorSocket = os.Getenv("NEXVARIN_CONSOLE_CONNECTOR_SOCKET")
	engine := os.Getenv("NEXVARIN_CONSOLE_ENGINE_ADDR")
	if c.connectorSocket != "" && (engine != "" || os.Getenv("NEXVARIN_CONSOLE_ENGINE_TOKEN_FILE") != "" || os.Getenv("NEXVARIN_API_TOKEN") != "" || os.Getenv("NEXVARIN_CONNECTOR_ENGINE_TOKEN_FILE") != "" || !validSocketPath(c.connectorSocket)) {
		return c, errors.New("connector mode requires an absolute socket and no direct Engine credentials or address")
	}
	if engine == "" {
		engine = "127.0.0.1:8080"
	}
	if !loopbackAddress(c.listen) || (c.connectorSocket == "" && (!loopbackAddress(engine) || c.listen == engine)) {
		return c, errors.New("Console and Engine require distinct literal IPv4 loopback addresses and valid ports")
	}
	c.origin, c.engineOrigin = "http://"+c.listen, "http://"+engine
	if c.connectorSocket != "" {
		c.engineOrigin = connectorOrigin
	}
	c.scope = Scope{
		ProjectID:       os.Getenv("NEXVARIN_CONSOLE_PROJECT_ID"),
		RepositoryID:    os.Getenv("NEXVARIN_CONSOLE_REPOSITORY_ID"),
		ProjectLabel:    os.Getenv("NEXVARIN_CONSOLE_PROJECT_LABEL"),
		RepositoryLabel: os.Getenv("NEXVARIN_CONSOLE_REPOSITORY_LABEL"),
	}
	if !uuidPattern.MatchString(c.scope.ProjectID) || !uuidPattern.MatchString(c.scope.RepositoryID) {
		return c, errors.New("configure canonical project and repository UUIDs")
	}
	if c.scope.ProjectLabel == "" {
		c.scope.ProjectLabel = "Configured project"
	}
	if c.scope.RepositoryLabel == "" {
		c.scope.RepositoryLabel = "Configured repository"
	}
	for _, label := range []string{c.scope.ProjectLabel, c.scope.RepositoryLabel} {
		if len(label) > 128 || strings.ContainsAny(label, "\r\n\x00") {
			return c, errors.New("invalid configured display label")
		}
	}
	var err error
	if c.connectorSocket == "" {
		c.engineToken, err = readPrivateFile(os.Getenv("NEXVARIN_CONSOLE_ENGINE_TOKEN_FILE"), 4096)
		if err != nil || len(c.engineToken) < 32 || !bearerPattern.MatchString(c.engineToken) {
			return c, errors.New("configure a protected Engine token file")
		}
	}

	hash, err := readPrivateFile(os.Getenv("NEXVARIN_CONSOLE_PASSWORD_HASH_FILE"), 512)
	if err != nil {
		return c, fmt.Errorf("password hash file: %w", err)
	}
	c.password, err = parsePasswordHash(hash)
	if err != nil {
		return c, errors.New("invalid operator password hash; provision with hash-password")
	}
	if c.engineToken != "" && c.password.verify(c.engineToken) {
		return c, errors.New("operator password must be independent of the Engine token")
	}
	return c, nil
}

// Only a fixed absolute local socket path; never a URL or a relative path.
func validSocketPath(p string) bool {
	return filepath.IsAbs(p) && filepath.Clean(p) == p && len(p) < 104 && !strings.ContainsAny(p, "\x00\r\n") && filepath.Base(p) != "."
}
