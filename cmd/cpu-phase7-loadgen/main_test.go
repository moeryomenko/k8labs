package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestBoundedLoadWithFakeTransport(t *testing.T) {
	var mu sync.Mutex

	calls := 0
	client := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		defer mu.Unlock()

		calls++

		if !r.Close || r.URL.Path != "/test" || r.URL.RawQuery != "a=1" {
			return nil, errors.New("bad request")
		}

		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("ok")), Header: make(http.Header)}, nil
	})}
	c := config{
		URL:         "http://127.0.0.1:1234/test?a=1",
		Rate:        4,
		Duration:    1,
		Connections: 2,
		Timeout:     time.Second,
		Keepalive:   false,
	}

	r, err := measure(context.Background(), c, client)
	if err != nil {
		t.Fatal(err)
	}

	if r.Dispatched != 4 || r.Completed != 4 || r.Errors != 0 || r.Statuses["200"] != 4 || r.Latency.P99 == nil ||
		r.Duration < 1 ||
		calls != 4 {
		t.Fatalf("bad report %+v calls %d", r, calls)
	}
}

func TestRejectRemoteAndUnbounded(t *testing.T) {
	c := config{URL: "http://127.0.0.1:1/", Rate: 1, Duration: 1, Connections: 1, Timeout: time.Second}
	for _, u := range []string{"http://example.com/", "http://192.0.2.1/", "http://localhost/", "http://user@127.0.0.1/", "https://127.0.0.1/"} {
		bad := c

		bad.URL = u
		if validate(bad) == nil {
			t.Fatalf("accepted %s", u)
		}
	}

	for _, rate := range []int{0, 1001} {
		bad := c

		bad.Rate = rate
		if validate(bad) == nil {
			t.Fatal("bad rate accepted")
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	called := false

	client := &http.Client{
		Transport: transportFunc(
			func(*http.Request) (*http.Response, error) { called = true; return nil, errors.New("unexpected") },
		),
	}
	if _, err := measure(ctx, c, client); err == nil || called {
		t.Fatal("canceled operation dispatched")
	}

	if err := run(context.Background(), []string{"--url", "http://192.0.2.1/", "--rate", "1"}, &bytes.Buffer{}, client); err == nil ||
		called {
		t.Fatal("remote operation dispatched")
	}
}

func TestErrorAccounting(t *testing.T) {
	client := &http.Client{
		Transport: transportFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("offline") }),
	}
	c := config{URL: "http://127.0.0.1/", Rate: 2, Duration: 1, Connections: 1, Timeout: time.Second}

	r, err := measure(context.Background(), c, client)
	if err != nil || r.Completed != 0 || r.Errors != 2 || len(r.ErrorKinds) != 1 || r.Latency.P50 != nil {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestDrainIncludedAndOutputPreflight(t *testing.T) {
	calls := 0
	client := &http.Client{Transport: transportFunc(func(*http.Request) (*http.Response, error) {
		calls++

		time.Sleep(350 * time.Millisecond)

		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("ok")), Header: make(http.Header)}, nil
	})}
	c := config{URL: "http://127.0.0.1/", Rate: 4, Duration: 1, Connections: 1, Timeout: time.Second}

	r, err := measure(context.Background(), c, client)
	if err != nil || r.Completed != 4 || r.Duration < 1.3 || r.Achieved > 3.1 {
		t.Fatalf("drain omitted: %+v %v", r, err)
	}

	path := filepath.Join(t.TempDir(), "existing")
	if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	calls = 0

	err = run(
		context.Background(),
		[]string{"--url", c.URL, "--rate", "1", "--duration", "1", "--out", path},
		&bytes.Buffer{},
		client,
	)
	if err == nil || calls != 0 {
		t.Fatal("traffic dispatched before output preflight")
	}

	data, err := os.ReadFile(path)
	if err != nil || string(data) != "keep" {
		t.Fatalf("existing output changed: %q %v", data, err)
	}
}
