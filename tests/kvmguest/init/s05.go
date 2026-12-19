//go:build linux

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/moeryomenko/k8labs/internal/guest"
	"github.com/moeryomenko/k8labs/internal/guest/tuning"
	"github.com/moeryomenko/k8labs/internal/ownership"
)

type s05Process struct {
	cmd     *exec.Cmd
	id      guest.ProcessIdentity
	stopped bool
}

func startS05(name string) (*s05Process, error) {
	// #nosec G204 -- The executable is fixed and name is selected by the two internal callers.
	cmd := exec.Command(
		"/cpu_burn",
		"--threads",
		"1",
		"--duration",
		"30",
		"--wait-file",
		"/state/s05-barrier",
		"--output",
		"/state/"+name+".json",
	)
	if err := cmd.Start(); err != nil {
		return nil, err
	}

	id, err := guest.ObserveProcess(cmd.Process.Pid)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()

		return nil, err
	}

	return &s05Process{cmd: cmd, id: id}, nil
}

func (p *s05Process) stop(ctx context.Context) error {
	if p.stopped {
		return nil
	}

	if err := guest.Fence(p.id); err != nil {
		return err
	}

	done := make(chan error, 1)
	go func() { done <- p.cmd.Wait() }()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-done:
		var exitErr *exec.ExitError
		if err != nil && !errors.As(err, &exitErr) {
			return err
		}

		p.stopped = true

		return nil
	}
}

type s05Env struct {
	owner            ownership.Identity
	boot             string
	target, pressure *s05Process
}

func (e *s05Env) check(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	actual, err := guest.ObserveProcess(e.target.id.PID)
	if err != nil {
		return err
	}

	if actual != e.target.id || actual.BootID != e.boot {
		return errors.New("owned process identity changed")
	}

	return nil
}

func (e *s05Env) Inspect(ctx context.Context, r tuning.Resource) (tuning.Observed, error) {
	if r.Kind != tuning.HostAffinity || r.Name != "" {
		return tuning.Observed{}, errors.New("unsupported fixture resource")
	}

	if err := e.check(ctx); err != nil {
		return tuning.Observed{}, err
	}

	var set unix.CPUSet
	if err := unix.SchedGetaffinity(e.target.id.PID, &set); err != nil {
		return tuning.Observed{}, err
	}

	parts := []string{}

	for i := 0; i < 2; i++ {
		if set.IsSet(i) {
			parts = append(parts, fmt.Sprint(i))
		}
	}

	if len(parts) == 0 || set.Count() != len(parts) {
		return tuning.Observed{}, errors.New("unexpected CPU inventory")
	}

	value, _ := json.Marshal(strings.Join(parts, ","))

	return tuning.Observed{Owner: e.owner, BootID: e.boot, Value: value}, nil
}

func (e *s05Env) Write(ctx context.Context, r tuning.Resource, before, after json.RawMessage, _ string) error {
	current, err := e.Inspect(ctx, r)
	if err != nil {
		return err
	}

	if string(current.Value) != string(before) {
		return errors.New("affinity changed")
	}

	var value string
	if err := json.Unmarshal(after, &value); err != nil {
		return err
	}

	var set unix.CPUSet

	switch value {
	case "0":
		set.Set(0)
	case "1":
		set.Set(1)
	case "0,1":
		set.Set(0)
		set.Set(1)
	default:
		return errors.New("unsupported fixture affinity")
	}

	return unix.SchedSetaffinity(e.target.id.PID, &set)
}
func (e *s05Env) Fence(ctx context.Context) error { return e.pressure.stop(ctx) }
func stopS05WithTimeout(p *s05Process) {
	c, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	_ = p.stop(c)
}

func setupS05(boot string, target, pressure *s05Process) (*s05Env, tuning.Session, tuning.Resource) {
	owner := ownership.Identity{
		Installation: "disposable-kvm",
		Network:      noneLabel,
		ClusterUID:   "local",
		OwnerUID:     "guest",
		Generation:   1,
	}
	env := &s05Env{owner: owner, boot: boot, target: target, pressure: pressure}
	session := tuning.Session{
		Store:  ownership.Store{Path: "/state/s05-journal.json"},
		Env:    env,
		Owner:  owner,
		BootID: boot,
	}

	return env, session, tuning.Resource{Kind: tuning.HostAffinity}
}

func waitS05Signal(ctx context.Context) error {
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		return errors.New("SIGINT not delivered")
	}

	return nil
}

func startS05Drift(
	ctx, leaseCtx context.Context,
	env *s05Env,
	session tuning.Session,
	resource tuning.Resource,
) (tuning.Observed, error) {
	baseline, err := env.Inspect(leaseCtx, resource)
	if err != nil || string(baseline.Value) != `"0,1"` {
		return tuning.Observed{}, fmt.Errorf("unexpected affinity baseline %s: %w", baseline.Value, err)
	}

	if err := session.Apply(leaseCtx, "first-block", resource, json.RawMessage(`"0"`)); err != nil {
		return tuning.Observed{}, err
	}

	observed, err := env.Inspect(leaseCtx, resource)
	if err != nil {
		return tuning.Observed{}, err
	}

	if err := env.Write(leaseCtx, resource, observed.Value, json.RawMessage(`"1"`), "test-drift"); err != nil {
		return tuning.Observed{}, err
	}

	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		return tuning.Observed{}, err
	}

	if err := waitS05Signal(ctx); err != nil {
		return tuning.Observed{}, err
	}

	return baseline, nil
}

func checkS05Drift(
	ctx context.Context,
	env *s05Env,
	session tuning.Session,
	resource tuning.Resource,
	pressure *s05Process,
) error {
	if err := session.Restore(ctx); err == nil {
		return errors.New("drift accepted")
	}

	if !pressure.stopped {
		return errors.New("pressure process survived fence")
	}

	_, dirty, err := session.Store.Read()
	if err != nil || !dirty {
		return errors.New("missing dirty barrier")
	}

	if err = session.Apply(ctx, "second-block", resource, json.RawMessage(`"0"`)); err == nil {
		return errors.New("second block admitted while dirty")
	}

	observed, err := env.Inspect(ctx, resource)
	if err != nil {
		return err
	}

	if err := env.Write(ctx, resource, observed.Value, json.RawMessage(`"0"`), "resolve-drift"); err != nil {
		return err
	}

	return session.Restore(ctx)
}

func verifyS05Affinity(
	ctx context.Context,
	env *s05Env,
	resource tuning.Resource,
	baseline tuning.Observed,
	message string,
) error {
	observed, err := env.Inspect(ctx, resource)
	if err != nil || string(observed.Value) != string(baseline.Value) {
		return errors.New(message)
	}

	return nil
}

func restoreS05First(
	ctx context.Context,
	env *s05Env,
	session tuning.Session,
	resource tuning.Resource,
	baseline tuning.Observed,
) error {
	if err := verifyS05Affinity(ctx, env, resource, baseline, "affinity restoration not verified"); err != nil {
		return err
	}

	return session.Apply(ctx, "second-block", resource, json.RawMessage(`"0"`))
}

func restoreS05Second(
	ctx context.Context,
	env *s05Env,
	session tuning.Session,
	resource tuning.Resource,
	baseline tuning.Observed,
) error {
	if err := session.Restore(ctx); err != nil {
		return err
	}

	if err := verifyS05Affinity(ctx, env, resource, baseline, "second restoration failed"); err != nil {
		return err
	}

	_, dirty, err := session.Store.Read()
	if err != nil || dirty {
		return errors.New("journal remains dirty")
	}

	return nil
}

func exerciseS05(
	ctx, leaseCtx context.Context,
	boot string,
	target, pressure *s05Process,
) error {
	env, session, resource := setupS05(boot, target, pressure)

	baseline, err := startS05Drift(ctx, leaseCtx, env, session, resource)
	if err != nil {
		return err
	}

	clean, done := context.WithTimeout(context.Background(), 6*time.Second)
	defer done()

	if err := checkS05Drift(clean, env, session, resource, pressure); err != nil {
		return err
	}

	if err := restoreS05First(clean, env, session, resource, baseline); err != nil {
		return err
	}

	if err := restoreS05Second(clean, env, session, resource, baseline); err != nil {
		return err
	}

	return target.stop(clean)
}

func runS05(boot string) error {
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT)
	defer cancel()

	leaseCtx, leaseCancel := context.WithTimeout(ctx, 10*time.Second)
	defer leaseCancel()

	release, err := ownership.Acquire(leaseCtx, "/state", []ownership.Scope{{Level: ownership.Run, Name: "s05-" + boot}})
	if err != nil {
		return err
	}
	defer release()

	target, err := startS05("target")
	if err != nil {
		return err
	}
	defer stopS05WithTimeout(target)

	pressure, err := startS05("pressure")
	if err != nil {
		return err
	}
	defer stopS05WithTimeout(pressure)

	if err := os.WriteFile("/state/s05-barrier", []byte("start"), 0o600); err != nil {
		return err
	}

	return exerciseS05(ctx, leaseCtx, boot, target, pressure)
}

func s05Check(boot string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, initPath, s05Flag, boot)

	out, err := cmd.CombinedOutput()
	if err != nil {
		fail("S05 child: %v %s", err, out)
	}

	fmt.Println("KVM-PASS S05")
}
