package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/moeryomenko/k8labs/internal/lab"
	"github.com/moeryomenko/k8labs/internal/ownership"
)

var errObserved = errors.New("test observed lifecycle")

type countingLabAdapter struct {
	observations atomic.Int32
	effects      atomic.Int32
}

func (a *countingLabAdapter) Observe(context.Context, lab.Goal) (lab.Observation, error) {
	a.observations.Add(1)
	return lab.Observation{}, errObserved
}

func (a *countingLabAdapter) Intent(
	context.Context,
	lab.Decision,
) (resultBefore, resultAfter json.RawMessage, resultErr error) {
	a.effects.Add(1)
	return nil, nil, errors.New("unexpected intent")
}

func (a *countingLabAdapter) InspectEffect(
	context.Context,
	lab.Decision,
) (effectOwner ownership.Identity, effectPresent bool, effectData json.RawMessage, effectErr error) {
	a.effects.Add(1)
	return ownership.Identity{}, false, nil, errors.New("unexpected inspect")
}

func (a *countingLabAdapter) ApplyEffect(context.Context, lab.Decision, string) (json.RawMessage, error) {
	a.effects.Add(1)
	return nil, errors.New("unexpected effect")
}

func TestLeaseSupervisorHelper(t *testing.T) {
	if os.Getenv("K8LABS_TEST_LEASE_SUPERVISOR") != "1" {
		t.Skip("subprocess helper")
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	root := os.Getenv("K8LABS_TEST_REPO")

	out := os.Getenv("K8LABS_TEST_OUTPUT")
	if err = Simulate(context.Background(), exe, filepath.Join(root, "testdata", "migration", "proposed", "placement-design.json"), filepath.Join(root, "testdata", "migration", "reference", "findings", "placement.json"), out); err != nil {
		t.Fatal(err)
	}
}

func TestL05InheritedRunLeaseBlocksDownUntilChildDies(t *testing.T) {
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}

	out := t.TempDir()
	ready := filepath.Join(t.TempDir(), "suite-ready")

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	supervisor := exec.Command(exe, "-test.run=^TestLeaseSupervisorHelper$")

	supervisor.Env = append(
		os.Environ(),
		"K8LABS_TEST_LEASE_SUPERVISOR=1",
		"K8LABS_TEST_FAULT=L05_HOLD",
		"K8LABS_TEST_LEASE_READY="+ready,
		"K8LABS_TEST_REPO="+root,
		"K8LABS_TEST_OUTPUT="+out,
	)
	if err = supervisor.Start(); err != nil {
		t.Fatal(err)
	}

	supervisorWaited := false
	defer func() {
		if !supervisorWaited {
			_ = supervisor.Process.Kill()
			_ = supervisor.Wait()
		}
	}()

	var suitePID int

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if data, e := os.ReadFile(ready); e == nil {
			suitePID, e = strconv.Atoi(string(data))
			if e != nil {
				t.Fatal(e)
			}

			break
		}

		time.Sleep(10 * time.Millisecond)
	}

	if suitePID <= 1 {
		t.Fatal("compiled suite never acquired inherited lease")
	}

	pidfd, err := unix.PidfdOpen(suitePID, 0)
	if err != nil {
		if process, findErr := os.FindProcess(suitePID); findErr == nil {
			_ = process.Kill()
			_ = process.Release()
		}

		t.Fatalf("open suite pidfd: %v", err)
	}

	defer func() { _ = unix.Close(pidfd) }()

	childKilled := false
	defer func() {
		if !childKilled {
			_ = unix.PidfdSendSignal(pidfd, syscall.SIGKILL, nil, 0)
		}
	}()

	leaseDir, owner, err := SyntheticLeaseScope(out)
	if err != nil {
		t.Fatal(err)
	}

	adapter := &countingLabAdapter{}
	executor := lab.Executor{
		LeaseDir:     leaseDir,
		JournalPath:  filepath.Join(t.TempDir(), "journal.json"),
		PlanDigest:   strings.Repeat("a", 64),
		OperationKey: "down",
		Owner:        owner,
		Adapter:      adapter,
	}
	blocked := func() {
		t.Helper()

		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()

		if err := executor.Run(ctx, lab.Down); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("down not blocked by held lease: %v", err)
		}

		if adapter.observations.Load() != 0 || adapter.effects.Load() != 0 {
			t.Fatal("down inspected or mutated while run lease held")
		}
	}
	blocked()

	if err = supervisor.Process.Kill(); err != nil {
		t.Fatal(err)
	}

	_ = supervisor.Wait()
	supervisorWaited = true

	blocked()

	dirs, err := readAttempts(out)
	if err != nil || len(dirs) != 1 {
		t.Fatalf("attempt: %v %v", dirs, err)
	}

	recoverCtx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	_, err = RecoverSimulation(recoverCtx, filepath.Join(out, dirs[0].Name()))

	cancel()

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("recovery ignored surviving child lease: %v", err)
	}

	if err = unix.PidfdSendSignal(pidfd, syscall.SIGKILL, nil, 0); err != nil {
		t.Fatal(err)
	}

	childKilled = true

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	if err = executor.Run(ctx, lab.Down); !errors.Is(err, errObserved) {
		t.Fatalf("lease not released after child death: %v", err)
	}

	if adapter.observations.Load() != 1 || adapter.effects.Load() != 0 {
		t.Fatalf("unexpected lifecycle calls: %d %d", adapter.observations.Load(), adapter.effects.Load())
	}

	if _, err = os.Stat(leaseDir); err != nil {
		t.Fatal(fmt.Errorf("persistent lease directory: %w", err))
	}
}
