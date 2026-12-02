package main

import (
	"testing"
)

func TestLoadDeploymentRouteIngressProcessConfig(t *testing.T) {
	baseEnvironment := map[string]string{
		deploymentRouteIngressCaddySocketEnv:   "/run/caddy/admin.sock",
		deploymentRouteIngressServerNameEnv:    "nexvarin",
		deploymentRouteIngressPreviewSuffixEnv: "preview.example.test",
	}

	lookupFrom := func(values map[string]string) func(string) (string, bool) {
		return func(name string) (string, bool) {
			value, exists := values[name]
			return value, exists
		}
	}

	t.Run("loads required values and default worker ID", func(t *testing.T) {
		config, err := loadDeploymentRouteIngressProcessConfig(
			lookupFrom(baseEnvironment),
		)
		if err != nil {
			t.Fatalf("load ingress process config: %v", err)
		}

		if config.SocketPath != baseEnvironment[deploymentRouteIngressCaddySocketEnv] {
			t.Errorf("socket path = %q", config.SocketPath)
		}
		if config.ServerName != baseEnvironment[deploymentRouteIngressServerNameEnv] {
			t.Errorf("server name = %q", config.ServerName)
		}
		if config.PreviewSuffix != baseEnvironment[deploymentRouteIngressPreviewSuffixEnv] {
			t.Errorf("preview suffix = %q", config.PreviewSuffix)
		}
		if config.WorkerID != deploymentRouteIngressDefaultWorkerID {
			t.Errorf(
				"worker ID = %q, want %q",
				config.WorkerID,
				deploymentRouteIngressDefaultWorkerID,
			)
		}
	})

	t.Run("uses configured worker ID", func(t *testing.T) {
		values := make(map[string]string, len(baseEnvironment)+1)
		for key, value := range baseEnvironment {
			values[key] = value
		}
		values[deploymentRouteIngressWorkerIDEnv] = "nexvarin-ingress-eu"

		config, err := loadDeploymentRouteIngressProcessConfig(
			lookupFrom(values),
		)
		if err != nil {
			t.Fatalf("load ingress process config: %v", err)
		}
		if config.WorkerID != "nexvarin-ingress-eu" {
			t.Errorf("worker ID = %q", config.WorkerID)
		}
	})

	requiredVariables := []string{
		deploymentRouteIngressCaddySocketEnv,
		deploymentRouteIngressServerNameEnv,
		deploymentRouteIngressPreviewSuffixEnv,
	}

	for _, variable := range requiredVariables {
		t.Run("requires "+variable, func(t *testing.T) {
			values := make(map[string]string, len(baseEnvironment))
			for key, value := range baseEnvironment {
				values[key] = value
			}
			delete(values, variable)

			_, err := loadDeploymentRouteIngressProcessConfig(
				lookupFrom(values),
			)
			if err == nil {
				t.Fatalf("expected missing %s to be rejected", variable)
			}
		})
	}

	t.Run("rejects relative socket path", func(t *testing.T) {
		values := make(map[string]string, len(baseEnvironment))
		for key, value := range baseEnvironment {
			values[key] = value
		}
		values[deploymentRouteIngressCaddySocketEnv] = "run/caddy/admin.sock"

		_, err := loadDeploymentRouteIngressProcessConfig(lookupFrom(values))
		if err == nil {
			t.Fatal("expected relative socket path to be rejected")
		}
	})

	t.Run("rejects noncanonical socket path", func(t *testing.T) {
		values := make(map[string]string, len(baseEnvironment))
		for key, value := range baseEnvironment {
			values[key] = value
		}
		values[deploymentRouteIngressCaddySocketEnv] = "/run/caddy/../caddy/admin.sock"

		_, err := loadDeploymentRouteIngressProcessConfig(lookupFrom(values))
		if err == nil {
			t.Fatal("expected noncanonical socket path to be rejected")
		}
	})

	t.Run("rejects invalid Caddy server name", func(t *testing.T) {
		values := make(map[string]string, len(baseEnvironment))
		for key, value := range baseEnvironment {
			values[key] = value
		}
		values[deploymentRouteIngressServerNameEnv] = "../nexvarin"

		_, err := loadDeploymentRouteIngressProcessConfig(lookupFrom(values))
		if err == nil {
			t.Fatal("expected invalid Caddy server name to be rejected")
		}
	})

	t.Run("rejects invalid preview suffix", func(t *testing.T) {
		values := make(map[string]string, len(baseEnvironment))
		for key, value := range baseEnvironment {
			values[key] = value
		}
		values[deploymentRouteIngressPreviewSuffixEnv] = "*.example.test"

		_, err := loadDeploymentRouteIngressProcessConfig(lookupFrom(values))
		if err == nil {
			t.Fatal("expected invalid preview suffix to be rejected")
		}
	})

	t.Run("rejects worker ID with surrounding whitespace", func(t *testing.T) {
		values := make(map[string]string, len(baseEnvironment)+1)
		for key, value := range baseEnvironment {
			values[key] = value
		}
		values[deploymentRouteIngressWorkerIDEnv] = " nexvarin-ingress "

		_, err := loadDeploymentRouteIngressProcessConfig(lookupFrom(values))
		if err == nil {
			t.Fatal("expected invalid worker ID to be rejected")
		}
	})

	t.Run("rejects nil environment lookup", func(t *testing.T) {
		_, err := loadDeploymentRouteIngressProcessConfig(nil)
		if err == nil {
			t.Fatal("expected nil environment lookup to be rejected")
		}
	})
}
