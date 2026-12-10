// cmd-api exposes a shell command (API_CMD) as a REST API, with its
// healthcheck, manifest, Prometheus metrics and OpenAPI documentation.
package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"cmd-api/internal/command"
	"cmd-api/internal/logger"
	"cmd-api/internal/metrics"
	"cmd-api/internal/router"
	"cmd-api/internal/telemetry"
	"cmd-api/internal/utils"
)

//go:embed VERSION
var embeddedVersion string

// version is the semver of the build (VERSION file).
func version() string { return strings.TrimSpace(embeddedVersion) }

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg := telemetry.ConfigFromEnv(version())
	shutdownTelemetry, err := telemetry.Setup(ctx, cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	m, err := metrics.Setup(ctx, cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	// CMD_API_RUN_HOST / CMD_API_RUN_PORT, or FLASK_RUN_HOST / FLASK_RUN_PORT
	// kept from the Flask version so existing deployments don't change.
	addr := net.JoinHostPort(utils.GetCmdAPIEnv("RUN_HOST", "0.0.0.0"), utils.GetCmdAPIEnv("RUN_PORT", "8080"))
	srv := &http.Server{
		Addr:              addr,
		Handler:           router.New(m.Handler, version()),
		ReadHeaderTimeout: 10 * time.Second,
	}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
		command.Wait(sctx)
		_ = m.Shutdown(sctx)
		_ = shutdownTelemetry(sctx)
	}()

	logger.Msg(ctx, "START", fmt.Sprintf("the cmd-api API is up, version %s (listening on %s)", version(), addr))
	if command.APICmd() == "" {
		logger.Quiet(ctx, "WARN", "[main] API_CMD is not defined: the command endpoints will answer 403")
	}
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Msg(ctx, "ERROR", fmt.Sprintf("[main] server error: %v", err))
		os.Exit(1)
	}
	// wait for the async commands and the telemetry flush
	<-stopped
}
