package service

import (
	"errors"

	"go.opentelemetry.io/otel/metric"
)

type Metrics struct {
	requestRate                                  metric.Float64Gauge
	requestDuration                              metric.Float64Histogram
	requestErrors                                metric.Int64Counter
	pgDuration, pgWait, redisDuration, redisWait metric.Float64Histogram
}

func NewMetrics(m metric.Meter) (*Metrics, error) {
	requestBuckets := []float64{.5, 1, 2, 5, 10, 20, 50, 100, 200, 500, 1000, 2000, 5000}
	dependencyBuckets := []float64{.1, .25, .5, 1, 2, 5, 10, 25, 50, 100, 500}
	poolBuckets := []float64{.01, .05, .1, .5, 1, 5, 25, 100, 500}

	var result Metrics

	errs := make([]error, 0, 7)

	var err error

	result.requestRate, err = m.Float64Gauge("http.server.request.rate", metric.WithUnit("1/s"))
	errs = append(errs, err)
	result.requestDuration, err = m.Float64Histogram(
		"http.server.request.duration",
		metric.WithUnit("ms"),
		metric.WithExplicitBucketBoundaries(requestBuckets...),
	)
	errs = append(errs, err)
	result.requestErrors, err = m.Int64Counter("http.server.request.errors")
	errs = append(errs, err)
	result.pgDuration, err = m.Float64Histogram(
		"db.client.operation.duration",
		metric.WithUnit("ms"),
		metric.WithExplicitBucketBoundaries(dependencyBuckets...),
	)
	errs = append(errs, err)
	result.pgWait, err = m.Float64Histogram(
		"db.client.pool.wait.duration",
		metric.WithUnit("ms"),
		metric.WithExplicitBucketBoundaries(poolBuckets...),
	)
	errs = append(errs, err)
	result.redisDuration, err = m.Float64Histogram(
		"cache.client.operation.duration",
		metric.WithUnit("ms"),
		metric.WithExplicitBucketBoundaries(dependencyBuckets...),
	)
	errs = append(errs, err)
	result.redisWait, err = m.Float64Histogram(
		"cache.client.pool.wait.duration",
		metric.WithUnit("ms"),
		metric.WithExplicitBucketBoundaries(poolBuckets...),
	)

	errs = append(errs, err)
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}

	return &result, nil
}
