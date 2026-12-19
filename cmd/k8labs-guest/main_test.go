//go:build linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/execx"
	"github.com/moeryomenko/k8labs/internal/guest"
)

func TestIdentityAndRejectMutations(t *testing.T) {
	now := time.Now()
	r := guest.Request{
		Version:   guest.Version,
		Method:    guest.Inspect,
		Identity:  guest.Identity{RunID: "r", AttemptID: "a", OperationID: "o", BootID: bootLabel},
		Operation: "identity",
		Deadline:  now.Add(time.Minute),
	}
	boot := func(context.Context) (string, error) { return bootLabel, nil }
	clock := func() time.Time { return now }
	request, _ := json.Marshal(r)

	var out bytes.Buffer
	if err := run(context.Background(), bytes.NewReader(request), &out, boot, clock); err != nil {
		t.Fatal(err)
	}

	var response guest.Response
	if err := json.Unmarshal(out.Bytes(), &response); err != nil || response.State != "ready" {
		t.Fatalf("response %s err %v", out.String(), err)
	}

	r.Method = guest.Start

	request, _ = json.Marshal(r)
	if err := run(context.Background(), bytes.NewReader(request), &out, boot, clock); err == nil {
		t.Fatal("unsupported mutation accepted")
	}

	if err := run(context.Background(), strings.NewReader(`{} {}`), &out, boot, clock); err == nil {
		t.Fatal("multiple requests accepted")
	}
}

func TestSSHIdentityRoundTrip(t *testing.T) {
	now := time.Now()
	deadline := now.Add(time.Minute)

	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()

	r := guest.Request{
		Version:   guest.Version,
		Method:    guest.Inspect,
		Identity:  guest.Identity{RunID: "r", AttemptID: "a", OperationID: "o", BootID: bootLabel},
		Operation: "identity",
		Deadline:  deadline,
	}
	transport := guest.SSH{
		Binary:     "/usr/bin/ssh",
		KnownHosts: "/trusted/known_hosts",
		PrivateKey: "/trusted/key",
		Target:     "guest@node",
		Run: func(ctx context.Context, p execx.Request) (execx.Result, error) {
			var output bytes.Buffer

			err := run(
				ctx,
				bytes.NewReader(p.Stdin),
				&output,
				func(context.Context) (string, error) { return bootLabel, nil },
				func() time.Time { return now },
			)

			return execx.Result{Stdout: output.Bytes()}, err
		},
	}

	resp, err := transport.Call(ctx, r)
	if err != nil || resp.State != "ready" || resp.Identity != r.Identity {
		t.Fatalf("response=%v err=%v", resp, err)
	}
}
