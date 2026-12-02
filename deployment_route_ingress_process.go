package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	deploymentRouteIngressCaddySocketEnv   = "NEXVARIN_CADDY_ADMIN_SOCKET"
	deploymentRouteIngressServerNameEnv    = "NEXVARIN_CADDY_SERVER_NAME"
	deploymentRouteIngressPreviewSuffixEnv = "NEXVARIN_PREVIEW_SUFFIX"
	deploymentRouteIngressWorkerIDEnv      = "NEXVARIN_INGRESS_WORKER_ID"
)

type deploymentRouteIngressProcessConfig struct {
	SocketPath    string
	ServerName    string
	PreviewSuffix string
	WorkerID      string
}

func loadDeploymentRouteIngressProcessConfigFromEnvironment() (
	deploymentRouteIngressProcessConfig,
	error,
) {
	return loadDeploymentRouteIngressProcessConfig(os.LookupEnv)
}

func loadDeploymentRouteIngressProcessConfig(
	lookup func(string) (string, bool),
) (deploymentRouteIngressProcessConfig, error) {
	var config deploymentRouteIngressProcessConfig

	if lookup == nil {
		return config, errors.New("ingress process environment lookup is required")
	}

	required := func(name string) (string, error) {
		value, exists := lookup(name)
		if !exists || value == "" {
			return "", fmt.Errorf("%s is required in ingress mode", name)
		}
		if strings.TrimSpace(value) != value {
			return "", fmt.Errorf("%s must not contain surrounding whitespace", name)
		}
		if strings.ContainsAny(value, "\x00\r\n") {
			return "", fmt.Errorf("%s contains invalid characters", name)
		}
		return value, nil
	}

	socketPath, err := required(deploymentRouteIngressCaddySocketEnv)
	if err != nil {
		return config, err
	}
	if !filepath.IsAbs(socketPath) ||
		filepath.Clean(socketPath) != socketPath {
		return config, fmt.Errorf(
			"%s must be a clean absolute filesystem path",
			deploymentRouteIngressCaddySocketEnv,
		)
	}

	serverName, err := required(deploymentRouteIngressServerNameEnv)
	if err != nil {
		return config, err
	}
	if _, err := caddyAdminServerRoutesPath(serverName); err != nil {
		return config, fmt.Errorf(
			"configure %s: %w",
			deploymentRouteIngressServerNameEnv,
			err,
		)
	}

	previewSuffix, err := required(deploymentRouteIngressPreviewSuffixEnv)
	if err != nil {
		return config, err
	}
	previewSuffix, err = normalizeDeploymentRoutePreviewSuffix(previewSuffix)
	if err != nil {
		return config, fmt.Errorf(
			"configure %s: %w",
			deploymentRouteIngressPreviewSuffixEnv,
			err,
		)
	}

	workerID, exists := lookup(deploymentRouteIngressWorkerIDEnv)
	if !exists || workerID == "" {
		workerID = deploymentRouteIngressDefaultWorkerID
	}
	if strings.TrimSpace(workerID) != workerID ||
		strings.ContainsAny(workerID, "\x00\r\n") {
		return config, fmt.Errorf(
			"%s contains invalid characters or surrounding whitespace",
			deploymentRouteIngressWorkerIDEnv,
		)
	}
	workerID, err = normalizeOperationWorkerID(workerID)
	if err != nil {
		return config, fmt.Errorf(
			"configure %s: %w",
			deploymentRouteIngressWorkerIDEnv,
			err,
		)
	}

	config = deploymentRouteIngressProcessConfig{
		SocketPath:    socketPath,
		ServerName:    serverName,
		PreviewSuffix: previewSuffix,
		WorkerID:      workerID,
	}

	return config, nil
}
