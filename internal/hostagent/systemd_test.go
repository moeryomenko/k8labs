package hostagent

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

type systemdRecorder struct {
	commands [][]string
	failAt   int
}

func (r *systemdRecorder) Run(ctx context.Context, args []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	r.commands = append(r.commands, append([]string(nil), args...))
	if len(r.commands) == r.failAt {
		return errors.New("injected systemd failure")
	}

	return nil
}

type unitGuard struct {
	calls  int
	failAt int
}

func (g *unitGuard) Check(ctx context.Context, plan InstallPlan) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	if plan.Address != exampleHostIP || plan.Unit == "" {
		return errors.New("wrong unit")
	}

	g.calls++
	if g.calls == g.failAt {
		return errors.New("fence lost")
	}

	return nil
}

func TestSystemdBackendWithInjectedRunner(t *testing.T) {
	runner, guard := &systemdRecorder{}, &unitGuard{}

	backend, err := NewSystemdBackend(runner, guard)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	plan := InstallPlan{Address: exampleHostIP, Unit: "fixture"}
	if err := Start(ctx, plan, backend); err != nil {
		t.Fatal(err)
	}

	want := [][]string{
		{userFlag, "daemon-reload"},
		{userFlag, "reload-or-restart", "k8labs-hypervisor-agent.service"},
		{userFlag, "is-active", "--quiet", "k8labs-hypervisor-agent.service"},
	}
	if !reflect.DeepEqual(runner.commands, want) {
		t.Fatalf("commands %v", runner.commands)
	}

	guard.failAt = guard.calls + 1

	before := len(runner.commands)
	if err := backend.Restart(ctx, plan); err == nil || len(runner.commands) != before {
		t.Fatal("lost fence reached runner")
	}

	if _, err := NewSystemdBackend(nil, guard); err == nil {
		t.Fatal("nil runner accepted")
	}
}
