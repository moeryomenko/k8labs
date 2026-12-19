// Command cpu-limits-phase8-service serves the Phase 8 reference workload.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/moeryomenko/k8labs/internal/phase8/service"
)

func env(name, def string) string {
	if v, ok := os.LookupEnv(name); ok {
		return v
	}

	return def
}

func envInt(name string, def int) (int, error) {
	raw, ok := os.LookupEnv(name)
	if !ok {
		return def, nil
	}

	v, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("invalid %s", name)
	}

	return v, nil
}

type serviceSettings struct {
	config            service.Config
	pgURL, redisURL   string
	endpoint, address string
	pgSize, redisSize int
	ratio             float64
}

func readServiceSettings() (serviceSettings, error) {
	pgSize, err := envInt("POSTGRES_POOL_SIZE", 16)
	if err != nil {
		return serviceSettings{}, err
	}

	redisSize, err := envInt("REDIS_POOL_SIZE", 16)
	if err != nil {
		return serviceSettings{}, err
	}

	iterations, err := envInt("CPU_ITERATIONS", 20000)
	if err != nil || iterations < 0 {
		return serviceSettings{}, errors.New("invalid CPU_ITERATIONS")
	}

	ratio, err := strconv.ParseFloat(env("OTEL_TRACES_SAMPLER_ARG", "0.1"), 64)
	if err != nil {
		return serviceSettings{}, errors.New("invalid OTEL_TRACES_SAMPLER_ARG")
	}

	mix, profile := env("WORKLOAD_MIX", "balanced"), env("WORKLOAD_PROFILE", "db-cache-mixed")

	config := service.Config{Mix: mix, Profile: profile, CPUIterations: uint64(iterations)}
	if err := service.ValidateConfig(config); err != nil {
		return serviceSettings{}, err
	}

	pgURL := env("POSTGRES_URL", "postgres://bench:bench@postgres:5432/bench")
	redisURL := env("REDIS_URL", "redis://redis:6379")
	endpoint := env("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	address := env("LISTEN_ADDR", "0.0.0.0:8080")

	if err := service.ValidateBackend(pgURL, redisURL, pgSize, redisSize); err != nil {
		return serviceSettings{}, err
	}

	if err := service.ValidateTelemetry(endpoint, ratio); err != nil {
		return serviceSettings{}, err
	}

	return serviceSettings{
		config:    config,
		pgURL:     pgURL,
		redisURL:  redisURL,
		endpoint:  endpoint,
		address:   address,
		pgSize:    pgSize,
		redisSize: redisSize,
		ratio:     ratio,
	}, nil
}

func validateServiceListen(address string) error {
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		return errors.New("invalid LISTEN_ADDR")
	}

	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber < 1 || portNumber > 65535 {
		return errors.New("invalid LISTEN_ADDR")
	}

	return nil
}

func migrateUntilReady(ctx context.Context, backend *service.Backend) error {
	for attempt := 0; attempt < 60; attempt++ {
		attemptCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := backend.Migrate(attemptCtx)

		cancel()

		if err == nil {
			return nil
		}

		if attempt == 59 {
			return fmt.Errorf("schema never became ready: %w", err)
		}

		timer := time.NewTimer(2 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}

	return nil
}

func serveService(ctx context.Context, server *http.Server, done <-chan error) error {
	select {
	case err := <-done:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}

		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()

		shutdownErr := server.Shutdown(shutdownCtx)

		serveErr := <-done
		if errors.Is(serveErr, http.ErrServerClosed) {
			serveErr = nil
		}

		return errors.Join(shutdownErr, serveErr)
	}
}

func run(ctx context.Context) (result error) {
	settings, err := readServiceSettings()
	if err != nil {
		return err
	}

	if err := validateServiceListen(settings.address); err != nil {
		return err
	}

	telemetry, err := service.NewTelemetry(
		ctx,
		settings.endpoint,
		settings.config.Profile,
		settings.config.Mix,
		settings.ratio,
	)
	if err != nil {
		return err
	}

	defer func() {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()

		result = errors.Join(result, telemetry.Shutdown(closeCtx))
	}()

	connectCtx, cancel := context.WithTimeout(ctx, 10*time.Second)

	backend, err := service.Open(
		connectCtx,
		settings.pgURL,
		settings.redisURL,
		settings.pgSize,
		settings.redisSize,
		telemetry.Metrics,
	)

	cancel()

	if err != nil {
		return err
	}

	defer func() { result = errors.Join(result, backend.Close()) }()

	app, err := service.New(settings.config, backend, telemetry.Metrics, telemetry.Tracer)
	if err != nil {
		return err
	}

	if err := migrateUntilReady(ctx, backend); err != nil {
		return err
	}

	server := &http.Server{
		Addr:              settings.address,
		Handler:           app.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      35 * time.Second,
		IdleTimeout:       30 * time.Second,
	}

	done := make(chan error, 1)
	go func() { done <- server.ListenAndServe() }()

	return serveService(ctx, server, done)
}
func main() { os.Exit(mainExit()) }

func mainExit() int {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	if err := run(ctx); err != nil {
		log.Print(err)
		return 1
	}

	return 0
}
