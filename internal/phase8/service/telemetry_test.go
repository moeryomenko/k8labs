package service

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"

	metricsv1 "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	tracev1 "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/grpc"
)

type metricCollector struct {
	metricsv1.UnimplementedMetricsServiceServer
	mu    sync.Mutex
	names map[string]bool
}

func (c *metricCollector) Export(
	_ context.Context,
	r *metricsv1.ExportMetricsServiceRequest,
) (*metricsv1.ExportMetricsServiceResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	for _, res := range r.ResourceMetrics {
		for _, scope := range res.ScopeMetrics {
			for _, m := range scope.Metrics {
				c.names[m.Name] = true
			}
		}
	}

	return &metricsv1.ExportMetricsServiceResponse{}, nil
}

type traceCollector struct {
	tracev1.UnimplementedTraceServiceServer
	mu    sync.Mutex
	count int
}

func (c *traceCollector) Export(
	_ context.Context,
	r *tracev1.ExportTraceServiceRequest,
) (*tracev1.ExportTraceServiceResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	for _, res := range r.ResourceSpans {
		for _, scope := range res.ScopeSpans {
			c.count += len(scope.Spans)
		}
	}

	return &tracev1.ExportTraceServiceResponse{}, nil
}

func TestOTLPExportToLocalCollector(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	server := grpc.NewServer()
	m := &metricCollector{names: map[string]bool{}}
	tr := new(traceCollector)

	metricsv1.RegisterMetricsServiceServer(server, m)

	tracev1.RegisterTraceServiceServer(server, tr)
	go func() { _ = server.Serve(listener) }()

	t.Cleanup(func() { server.Stop(); _ = listener.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	tel, err := NewTelemetry(ctx, "http://"+listener.Addr().String(), "test", "balanced", 1)
	if err != nil {
		t.Fatal(err)
	}

	_, span := tel.Tracer.Start(ctx, "test-span")
	span.End()
	tel.Metrics.requestDuration.Record(ctx, 5)

	if err = tel.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}

	m.mu.Lock()
	hasMetric := m.names["http.server.request.duration"]
	m.mu.Unlock()
	tr.mu.Lock()
	count := tr.count
	tr.mu.Unlock()

	if !hasMetric || count == 0 {
		t.Fatalf("missing exports: metric=%v spans=%d", hasMetric, count)
	}
}
