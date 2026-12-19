package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestCommandAndGuards(t *testing.T) {
	args, err := command(map[int]int{6443: 20009, 2379: 20011})
	if err != nil || !strings.Contains(args[2], "TCP-LISTEN:20009,fork,reuseaddr TCP:169.254.1.2:20009") ||
		!strings.HasSuffix(args[2], " & wait") {
		t.Fatalf("args %v err %v", args, err)
	}

	for _, p := range []map[int]int{{6443: 20009}, {6443: 20009, 2379: 20009}, {6443: -1, 2379: 20011}} {
		if _, err = command(p); err == nil {
			t.Fatal("accepted invalid ports")
		}
	}
}

func TestExplicitImageAndApprovalBeforeReads(t *testing.T) {
	calls := 0
	run := func(context.Context, []string, []byte) ([]byte, error) { calls++; return nil, nil }

	s := settings{
		Context:          "test",
		Namespace:        "hypervisor-system",
		Deployment:       "controller-manager",
		ClusterNamespace: defaultLabel,
		Image:            "docker.io/alpine/socat:latest",
	}
	if _, err := execute(context.Background(), s, run); err == nil {
		t.Fatal("accepted mutable image")
	}

	s.Image = "docker.io/alpine/socat@sha256:" + strings.Repeat("a", 64)
	if _, err := execute(context.Background(), s, run); err == nil {
		t.Fatal("accepted missing approval")
	}

	if calls != 0 {
		t.Fatal("read before validation")
	}
}

func TestDryRunAndApprovedPatchWithFakeClient(t *testing.T) {
	s := settings{
		Context:          "explicit-context",
		Namespace:        "hypervisor-system",
		Deployment:       "controller-manager",
		ClusterNamespace: defaultLabel,
		Image:            "docker.io/alpine/socat@sha256:" + strings.Repeat("a", 64),
		Dry:              true,
	}

	var (
		calls [][]string
		patch []byte
	)

	run := func(_ context.Context, args []string, input []byte) ([]byte, error) {
		calls = append(calls, args)

		if input != nil {
			patch = input
		}

		if len(calls) == 1 {
			return []byte(
				`{"items":[{"status":{"publishedPorts":[{"vmPort":6443,"hostPort":20009},{"vmPort":2379,"hostPort":20011}]}}]}`,
			), nil
		}

		return nil, nil
	}

	out, err := execute(context.Background(), s, run)
	if err != nil || len(calls) != 1 || !strings.Contains(out, "20009") {
		t.Fatalf("dry %q %v %v", out, err, calls)
	}

	calls = nil
	s.Dry = false
	s.Confirm = true

	out, err = execute(context.Background(), s, run)
	if err != nil || len(calls) != 3 || !strings.HasPrefix(out, "applied ") {
		t.Fatalf("apply %q %v %v", out, err, calls)
	}

	var doc map[string]any
	if err = json.Unmarshal(patch, &doc); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(string(patch), s.Image) || !strings.Contains(string(patch), "loopback-forward") {
		t.Fatalf("patch %s", patch)
	}
}

func TestRejectsMultipleMachinesAndDuplicatePorts(t *testing.T) {
	s := settings{
		Context:          "ctx",
		Namespace:        "ns",
		Deployment:       "dep",
		ClusterNamespace: defaultLabel,
		Image:            "docker.io/alpine/socat@sha256:" + strings.Repeat("a", 64),
		Dry:              true,
	}

	for _, raw := range []string{`{"items":[{"status":{"publishedPorts":[{"vmPort":6443,"hostPort":1}]}},{"status":{"publishedPorts":[{"vmPort":2379,"hostPort":2}]}}]}`, `{"items":[{"status":{"publishedPorts":[{"vmPort":6443,"hostPort":1},{"vmPort":6443,"hostPort":2}]}}]}`} {
		calls := 0

		_, err := execute(
			context.Background(),
			s,
			func(context.Context, []string, []byte) ([]byte, error) { calls++; return []byte(raw), nil },
		)
		if err == nil || calls != 1 {
			t.Fatalf("invalid machine list %s: %v", raw, err)
		}
	}
}
