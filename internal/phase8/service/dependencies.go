package service

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

type Backend struct {
	pg      *pgxpool.Pool
	redis   *redis.Client
	slots   chan struct{}
	metrics *Metrics
}

func ValidateBackend(pgURL, redisURL string, pgSize, redisSize int) error {
	if pgSize < 1 || pgSize > 10000 || redisSize < 1 || redisSize > 10000 {
		return errors.New("invalid pool sizes")
	}

	if _, err := pgxpool.ParseConfig(pgURL); err != nil {
		return fmt.Errorf("invalid PostgreSQL URL: %w", err)
	}

	if _, err := redis.ParseURL(redisURL); err != nil {
		return fmt.Errorf("invalid Redis URL: %w", err)
	}

	return nil
}

func Open(ctx context.Context, pgURL, redisURL string, pgSize, redisSize int, m *Metrics) (*Backend, error) {
	if pgSize < 1 || pgSize > 10000 || redisSize < 1 || redisSize > 10000 || m == nil {
		return nil, errors.New("invalid pool sizes")
	}

	pgConfig, err := pgxpool.ParseConfig(pgURL)
	if err != nil {
		return nil, fmt.Errorf("invalid PostgreSQL URL: %w", err)
	}

	pgConfig.MaxConns = int32(pgSize)

	pg, err := pgxpool.NewWithConfig(ctx, pgConfig)
	if err != nil {
		return nil, err
	}

	ro, err := redis.ParseURL(redisURL)
	if err != nil {
		pg.Close()
		return nil, fmt.Errorf("invalid Redis URL: %w", err)
	}

	ro.PoolSize = redisSize
	ro.MaxActiveConns = redisSize
	ro.MaxRetries = -1
	ro.ContextTimeoutEnabled = true

	b := &Backend{pg: pg, redis: redis.NewClient(ro), slots: make(chan struct{}, redisSize), metrics: m}
	if err = b.redis.Ping(ctx).Err(); err != nil {
		pg.Close()
		return nil, errors.Join(err, b.redis.Close())
	}

	return b, nil
}
func (b *Backend) Close() error { b.pg.Close(); return b.redis.Close() }
func (b *Backend) Migrate(ctx context.Context) error {
	_, err := b.pg.Exec(ctx, "CREATE TABLE IF NOT EXISTS items (id BIGINT PRIMARY KEY, payload TEXT NOT NULL)")
	return err
}

func (b *Backend) Ping(ctx context.Context) error {
	return errors.Join(b.pg.Ping(ctx), b.redis.Ping(ctx).Err())
}

func (b *Backend) postgres(ctx context.Context, operation string, fn func(*pgxpool.Conn) error) error {
	start := time.Now()

	conn, err := b.pg.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()

	attrs := metric.WithAttributes(attribute.String("db.system", "postgresql"))
	b.metrics.pgWait.Record(ctx, float64(time.Since(start))/float64(time.Millisecond), attrs)
	start = time.Now()
	err = fn(conn)

	b.metrics.pgDuration.Record(
		ctx,
		float64(time.Since(start))/float64(time.Millisecond),
		metric.WithAttributes(attribute.String("db.system", "postgresql"), attribute.String("db.operation.name", operation)),
	)

	return err
}

func (b *Backend) cache(ctx context.Context, operation string, fn func() error) error {
	start := time.Now()

	select {
	case b.slots <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}

	defer func() { <-b.slots }()

	b.metrics.redisWait.Record(
		ctx,
		float64(time.Since(start))/float64(time.Millisecond),
		metric.WithAttributes(attribute.String("cache.system", "redis")),
	)
	start = time.Now()
	err := fn()

	b.metrics.redisDuration.Record(
		ctx,
		float64(time.Since(start))/float64(time.Millisecond),
		metric.WithAttributes(attribute.String("cache.system", "redis"), attribute.String("db.operation.name", operation)),
	)

	return err
}

func (b *Backend) Read(ctx context.Context, id int64) error {
	key := "item:" + strconv.FormatInt(id, 10)

	var value string

	err := b.cache(ctx, "get", func() error { var e error; value, e = b.redis.Get(ctx, key).Result(); return e })
	if err == nil {
		return nil
	}

	if !errors.Is(err, redis.Nil) {
		return err
	}

	err = b.postgres(ctx, "select", func(c *pgxpool.Conn) error {
		e := c.QueryRow(ctx, "SELECT payload FROM items WHERE id = $1", id).Scan(&value)
		if errors.Is(e, pgx.ErrNoRows) {
			value = "missing"
			return nil
		}

		return e
	})
	if err != nil {
		return err
	}

	return b.cache(ctx, "set", func() error { return b.redis.Set(ctx, key, value, 60*time.Second).Err() })
}

func (b *Backend) Write(ctx context.Context, id int64, payload string) error {
	if err := b.postgres(ctx, "upsert", func(c *pgxpool.Conn) error {
		_, err := c.Exec(ctx, "INSERT INTO items (id, payload) VALUES ($1, $2) ON CONFLICT (id) DO UPDATE SET payload = EXCLUDED.payload", id, payload)
		return err
	}); err != nil {
		return err
	}

	return b.cache(ctx, "set", func() error {
		return b.redis.Set(ctx, "item:"+strconv.FormatInt(id, 10), payload, 60*time.Second).Err()
	})
}
