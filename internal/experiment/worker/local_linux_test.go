//go:build linux

package worker

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/guest"
)

type (
	fakeAttacher           struct{ count int }
	fakeDescendantAttacher struct {
		fakeAttacher
		empty  bool
		fences int
	}
)

func (f *fakeDescendantAttacher) GroupEmpty(context.Context, string) (bool, error) {
	return f.empty, nil
}

func (f *fakeDescendantAttacher) FenceGroup(context.Context, string) error {
	f.fences++
	f.empty = true

	return nil
}

type cancelAttacher struct {
	fakeAttacher
	cancel context.CancelFunc
}

func TestReviewedChurnStopsThreadsAndVerifiesDescendants(t *testing.T) {
	cc, err := exec.LookPath("gcc")
	if err != nil {
		t.Skip("gcc unavailable")
	}

	root := t.TempDir()
	if err = os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}

	binary := filepath.Join(root, "task_churn")

	cmd := exec.Command(cc, "-O2", "-pthread", "../../../research/sched-core-delta/experiments/task_churn.c", "-o", binary)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("compile: %v: %s", err, out)
	}

	raw, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}

	attacher := &fakeDescendantAttacher{}

	backend, err := NewLocalBackend(
		root,
		map[string]ApprovedWorkload{binary: {Kind: workloadChurn, SHA256: fmt.Sprintf("%x", sha256.Sum256(raw))}},
		attacher,
	)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	w := Workload{
		Kind:         workloadChurn,
		Binary:       binary,
		Output:       filepath.Join(root, "out"),
		LoadBarrier:  filepath.Join(root, "load"),
		ProbeBarrier: filepath.Join(root, "probe"),
		Rate:         100,
		WorkUS:       300000,
		Duration:     2,
		CPUs:         1,
	}

	args, err := w.Command()
	if err != nil {
		t.Fatal(err)
	}

	proc, err := backend.Start(ctx, statusOwned, workloadChurn, args)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), time.Second)
		defer stop()

		_ = proc.Stop(cleanup)
		_ = backend.Close()
	})

	if err = backend.Release(ctx, w.ProbeBarrier); err != nil {
		t.Fatal(err)
	}

	p := proc.(*localProcess)
	deadline := time.Now().Add(time.Second)
	observed := false

	for time.Now().Before(deadline) {
		entries, e := os.ReadDir(fmt.Sprintf("/proc/%d/task", p.cmd.Process.Pid))
		if e == nil && len(entries) > 1 {
			observed = true
			break
		}

		time.Sleep(10 * time.Millisecond)
	}

	if !observed {
		t.Fatal("churn threads not observed")
	}

	if err = proc.Stop(ctx); err != nil {
		t.Fatal(err)
	}

	if err = proc.Stop(ctx); err != nil || attacher.fences != 1 {
		t.Fatalf("non-idempotent fence %d %v", attacher.fences, err)
	}

	if err = backend.Close(); err != nil {
		t.Fatal(err)
	}

	gone, err := guest.WorkersGone(root)
	if err != nil || !gone {
		t.Fatalf("worker lock retained %v %v", gone, err)
	}
}

func (f *cancelAttacher) Attach(ctx context.Context, group string, pid int) error {
	if err := f.fakeAttacher.Attach(ctx, group, pid); err != nil {
		return err
	}

	f.cancel()

	return nil
}

func (f *fakeAttacher) Attach(_ context.Context, group string, pid int) error {
	if group != statusOwned || pid <= 0 {
		return fmt.Errorf("invalid attachment")
	}

	f.count++

	return nil
}

func TestLocalRejectsUnapprovedAndSymlinkInputs(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}

	binary := filepath.Join(root, "binary")
	if err := os.WriteFile(binary, []byte("not an executable"), 0o700); err != nil {
		t.Fatal(err)
	}

	link := filepath.Join(root, "link")
	if err := os.Symlink(binary, link); err != nil {
		t.Fatal(err)
	}

	digest := fmt.Sprintf("%x", sha256.Sum256([]byte("not an executable")))
	attacher := &fakeAttacher{}

	b, err := NewLocalBackend(
		root,
		map[string]ApprovedWorkload{binary: {Kind: fieldCpu, SHA256: digest}, link: {Kind: fieldCpu, SHA256: digest}},
		attacher,
	)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := b.Close(); err != nil {
			t.Error(err)
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	args := []string{
		link,
		durationFlag,
		"1",
		waitFileFlag,
		filepath.Join(root, "load"),
		"--output",
		filepath.Join(root, "out"),
	}
	if _, err = b.Start(ctx, statusOwned, fieldCpu, args); err == nil || attacher.count != 0 {
		t.Fatal("symlink accepted")
	}

	args[0] = "/unapproved"
	if _, err = b.Start(ctx, statusOwned, fieldCpu, args); err == nil || attacher.count != 0 {
		t.Fatal("unapproved binary accepted")
	}

	args[0] = binary
	if _, err = b.Start(ctx, statusOwned, workloadWakeup, args); err == nil || attacher.count != 0 {
		t.Fatal("wrong approved workload kind accepted")
	}

	barrier := filepath.Join(root, "load")
	if err = os.WriteFile(barrier, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err = b.Start(ctx, statusOwned, fieldCpu, args); err == nil || attacher.count != 0 {
		t.Fatal("stale barrier accepted")
	}

	if err = os.Remove(barrier); err != nil {
		t.Fatal(err)
	}

	args[len(args)-1] = barrier
	if _, err = b.Start(ctx, statusOwned, fieldCpu, args); err == nil || attacher.count != 0 {
		t.Fatal("identical output and barrier accepted")
	}

	args[len(args)-1] = filepath.Join(root, ".workers.lock")
	if _, err = b.Start(ctx, statusOwned, fieldCpu, args); err == nil || attacher.count != 0 {
		t.Fatal("reserved output accepted")
	}

	args[len(args)-1] = filepath.Join(root, "out")

	args[4] = filepath.Join(root, ".workers.lock")
	if _, err = b.Start(ctx, statusOwned, fieldCpu, args); err == nil || attacher.count != 0 {
		t.Fatal("reserved barrier accepted")
	}

	if b.Allows(workloadChurn) {
		t.Fatal("descendant-spawning workload allowed")
	}
}

func TestLocalReviewedCPUProcesses(t *testing.T) {
	cc, err := exec.LookPath("gcc")
	if err != nil {
		t.Skip("gcc unavailable")
	}

	cell, env := fixture(t)
	root := cell.LeaseDir
	binary := filepath.Join(root, "cpu_burn")

	cmd := exec.Command(cc, "-O2", "-pthread", "../../../research/sched-core-modes/experiments/cpu_burn.c", "-o", binary)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("compile test workload: %v: %s", err, out)
	}

	raw, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}

	digest := fmt.Sprintf("%x", sha256.Sum256(raw))
	attacher := &fakeAttacher{}

	backend, err := NewLocalBackend(root, map[string]ApprovedWorkload{binary: {Kind: fieldCpu, SHA256: digest}}, attacher)
	if err != nil {
		t.Fatal(err)
	}

	w := Workload{
		Kind:         fieldCpu,
		Binary:       binary,
		Output:       filepath.Join(root, "one.json"),
		LoadBarrier:  filepath.Join(root, "load"),
		ProbeBarrier: filepath.Join(root, "probe"),
		Threads:      1,
		Duration:     .1,
		CPUs:         2,
	}
	second := w
	second.Output = filepath.Join(root, "two.json")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	report, err := (Batch{Cell: cell, Backend: backend, Workloads: []Workload{w, second}}).RunMeasured(
		ctx,
		&fakeCounters{},
	)
	if err != nil {
		t.Fatal(err)
	}

	if len(report.Rows) != 2 || report.Counters["usage_usec"] != 6 || attacher.count != 2 || !env.fenced {
		t.Fatalf("report=%v attach=%d fenced=%v", report, attacher.count, env.fenced)
	}

	if err = backend.Close(); err != nil {
		t.Fatal(err)
	}

	gone, err := guest.WorkersGone(root)
	if err != nil || !gone {
		t.Fatalf("worker lock retained: %v %v", gone, err)
	}
}

func TestLocalCancellationStopsProcessAndReleasesFence(t *testing.T) {
	cc, err := exec.LookPath("gcc")
	if err != nil {
		t.Skip("gcc unavailable")
	}

	cell, env := fixture(t)
	root := cell.LeaseDir
	binary := filepath.Join(root, "cpu_burn")

	cmd := exec.Command(cc, "-O2", "-pthread", "../../../research/sched-core-modes/experiments/cpu_burn.c", "-o", binary)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("compile: %v: %s", err, out)
	}

	raw, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}

	digest := fmt.Sprintf("%x", sha256.Sum256(raw))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	attacher := &cancelAttacher{cancel: cancel}

	backend, err := NewLocalBackend(root, map[string]ApprovedWorkload{binary: {Kind: fieldCpu, SHA256: digest}}, attacher)
	if err != nil {
		t.Fatal(err)
	}

	w := Workload{
		Kind:         fieldCpu,
		Binary:       binary,
		Output:       filepath.Join(root, "out.json"),
		LoadBarrier:  filepath.Join(root, "load"),
		ProbeBarrier: filepath.Join(root, "probe"),
		Threads:      1,
		Duration:     2,
		CPUs:         2,
	}

	_, err = (Batch{Cell: cell, Backend: backend, Workloads: []Workload{w}}).RunMeasured(ctx, &fakeCounters{})
	if !errors.Is(err, context.Canceled) || !env.fenced || attacher.count != 1 {
		t.Fatalf("error=%v fenced=%v attach=%d", err, env.fenced, attacher.count)
	}

	if err = backend.Close(); err != nil {
		t.Fatal(err)
	}

	gone, err := guest.WorkersGone(root)
	if err != nil || !gone {
		t.Fatalf("worker lock retained: %v %v", gone, err)
	}
}
