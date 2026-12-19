package service

import (
	"context"
	"errors"
	"math"
	"net/url"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

type Telemetry struct {
	Metrics *Metrics
	Tracer  trace.Tracer
	meter   *sdkmetric.MeterProvider
	traces  *sdktrace.TracerProvider
}

func NewTelemetry(ctx context.Context, endpoint, profile, mix string, ratio float64) (*Telemetry, error) {
	if err := ValidateTelemetry(endpoint, ratio); err != nil {
		return nil, err
	}

	if endpoint == "" {
		metrics, err := NewMetrics(noop.NewMeterProvider().Meter("cpu-limit-bench"))
		return &Telemetry{Metrics: metrics, Tracer: tracenoop.NewTracerProvider().Tracer("cpu-limit-bench")}, err
	}

	me, err := otlpmetricgrpc.New(ctx, otlpmetricgrpc.WithEndpointURL(endpoint))
	if err != nil {
		return nil, err
	}

	te, err := otlptracegrpc.New(ctx, otlptracegrpc.WithEndpointURL(endpoint))
	if err != nil {
		return nil, errors.Join(err, me.Shutdown(ctx))
	}

	res := resource.NewSchemaless(
		attribute.String("service.name", "cpu-limit-bench"),
		attribute.String("service.version", "0.1.0"),
		attribute.String("workload.profile", profile),
		attribute.String("workload.mix", mix),
	)
	mp := sdkmetric.NewMeterProvider(
		sdkmetric.WithResource(res),
		sdkmetric.WithReader(sdkmetric.NewPeriodicReader(me, sdkmetric.WithInterval(10*time.Second))),
	)
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithResource(res),
		sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.TraceIDRatioBased(ratio))),
		sdktrace.WithBatcher(te),
	)

	metrics, err := NewMetrics(mp.Meter("cpu-limit-bench"))
	if err != nil {
		return nil, errors.Join(err, mp.Shutdown(ctx), tp.Shutdown(ctx))
	}

	return &Telemetry{Metrics: metrics, Tracer: tp.Tracer("cpu-limit-bench"), meter: mp, traces: tp}, nil
}

func ValidateTelemetry(endpoint string, ratio float64) error {
	if ratio < 0 || ratio > 1 || math.IsNaN(ratio) || math.IsInf(ratio, 0) {
		return errors.New("invalid trace sample ratio")
	}

	return validateTelemetryEndpoint(endpoint)
}

func validateTelemetryEndpoint(endpoint string) error {
	if endpoint == "" {
		return nil
	}

	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.Path != "" ||
		u.RawQuery != "" ||
		u.Fragment != "" {
		return errors.New("invalid OTLP endpoint")
	}

	return nil
}

func (t *Telemetry) Shutdown(ctx context.Context) error {
	var a, b error
	if t.meter != nil {
		a = t.meter.Shutdown(ctx)
	}

	if t.traces != nil {
		b = t.traces.Shutdown(ctx)
	}

	return errors.Join(a, b)
}
