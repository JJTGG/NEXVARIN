package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/jackc/pgx/v5/pgxpool"
)

func runDeploymentRouteIngressProcess(pool *pgxpool.Pool) error {
	if pool == nil {
		return errors.New("database pool is required in ingress mode")
	}

	config, err := loadDeploymentRouteIngressProcessConfigFromEnvironment()
	if err != nil {
		return fmt.Errorf("configure deployment route ingress: %w", err)
	}

	client, err := newCaddyAdminClient(caddyAdminClientConfig{
		SocketPath: config.SocketPath,
	})
	if err != nil {
		return fmt.Errorf("configure Caddy Admin API client: %w", err)
	}
	defer client.Close()

	adapter := caddyRouteMutator{
		Client:        client,
		ServerName:    config.ServerName,
		PreviewSuffix: config.PreviewSuffix,
	}

	reconciler := deploymentRouteReconciler{
		Pool:          pool,
		Adapter:       adapter,
		PreviewSuffix: config.PreviewSuffix,
	}

	runner := deploymentRouteIngressRunner{
		Pool:          pool,
		WorkerID:      config.WorkerID,
		ServerName:    config.ServerName,
		Reconciler:    reconciler,
		LeaseDuration: deploymentRouteReconcileLeaseDuration,
		PollInterval:  operationWorkerPollInterval,
	}

	signalContext, stopSignals := signal.NotifyContext(
		context.Background(),
		os.Interrupt,
		syscall.SIGTERM,
	)
	defer stopSignals()

	slog.Info(
		"deployment route ingress controller starting",
		"worker_id",
		config.WorkerID,
		"server_name",
		config.ServerName,
		"poll_interval",
		runner.PollInterval.String(),
		"lease_duration",
		runner.LeaseDuration.String(),
	)

	if err := runner.Run(signalContext); err != nil {
		return fmt.Errorf("run deployment route ingress controller: %w", err)
	}

	slog.Info("deployment route ingress controller stopped cleanly")
	return nil
}
