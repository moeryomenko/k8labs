//go:build linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/moeryomenko/k8labs/internal/guest/tuning"
	"github.com/moeryomenko/k8labs/internal/ownership"
)

const ownedGroup = "k8labs-s04-owned"

type s04Env struct {
	files tuning.Files
	root  *os.Root
	owner ownership.Identity
	boot  string
}

func (e s04Env) Inspect(ctx context.Context, r tuning.Resource) (tuning.Observed, error) {
	if r.Kind != tuning.Cgroup {
		return e.files.Inspect(ctx, r)
	}

	if r.Name != ownedGroup {
		return tuning.Observed{}, errors.New("unowned cgroup")
	}

	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return tuning.Observed{}, err
	}

	boot := strings.TrimSpace(string(b))
	if boot != e.boot {
		return tuning.Observed{}, errors.New("boot changed")
	}

	_, err = e.root.Stat(ownedGroup)

	value := "present"
	if os.IsNotExist(err) {
		value = "absent"
	} else if err != nil {
		return tuning.Observed{}, err
	}

	raw, _ := json.Marshal(value)

	return tuning.Observed{Owner: e.owner, BootID: boot, Value: raw}, nil
}

func (e s04Env) Write(ctx context.Context, r tuning.Resource, before, after json.RawMessage, key string) error {
	if r.Kind != tuning.Cgroup {
		return e.files.Write(ctx, r, before, after, key)
	}

	o, err := e.Inspect(ctx, r)
	if err != nil {
		return err
	}

	if string(o.Value) != string(before) {
		return errors.New("cgroup precondition changed")
	}

	var desired string
	if err := json.Unmarshal(after, &desired); err != nil {
		return err
	}

	switch desired {
	case "present":
		return e.root.Mkdir(ownedGroup, 0o755)
	case "absent":
		return e.root.Remove(ownedGroup)
	default:
		return errors.New("invalid group state")
	}
}

func (e s04Env) Fence(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	data, err := e.root.ReadFile(filepath.Join(ownedGroup, "cgroup.procs"))
	if os.IsNotExist(err) {
		return nil
	}

	if err != nil {
		return err
	}

	if strings.TrimSpace(string(data)) != "" {
		return errors.New("owned cgroup still has tasks")
	}

	return nil
}

func setupS04Session(boot, trigger string, debug, groups *os.Root) tuning.Session {
	owner := ownership.Identity{
		Installation: "disposable-kvm",
		Network:      noneLabel,
		ClusterUID:   "local",
		OwnerUID:     "guest",
		Generation:   1,
	}
	files := tuning.Files{
		Root:          debug,
		ModePath:      "sched/cgroup_mode",
		ExpectedOwner: owner,
		ExpectedBoot:  boot,
		Owner:         func(context.Context) (ownership.Identity, error) { return owner, nil },
		Boot: func(context.Context) (string, error) {
			b, e := os.ReadFile("/proc/sys/kernel/random/boot_id")
			return strings.TrimSpace(string(b)), e
		},
	}
	env := s04Env{files: files, root: groups, owner: owner, boot: boot}

	return tuning.Session{
		Store:  ownership.Store{Path: "/state/" + trigger + "-journal.json"},
		Env:    env,
		Owner:  owner,
		BootID: boot,
	}
}

func applyS04Session(ctx context.Context, s *tuning.Session) error {
	if err := s.Apply(ctx, "mode", tuning.Resource{Kind: tuning.Mode}, json.RawMessage(`"smp"`)); err != nil {
		return err
	}

	if err := s.Apply(ctx, "group", tuning.Resource{Kind: tuning.Cgroup, Name: ownedGroup}, json.RawMessage(`"present"`)); err != nil {
		return err
	}

	return nil
}

func triggerS04Interruption(ctx context.Context, trigger string) error {
	switch trigger {
	case s04Label:
		if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
			return err
		}

		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
			return errors.New("SIGINT not delivered")
		}
	case "g04":
		expired, cancelExpiry := context.WithTimeout(context.Background(), 100*time.Millisecond)
		<-expired.Done()
		cancelExpiry()

		if expired.Err() != context.DeadlineExceeded {
			return errors.New("deadline did not expire")
		}
	default:
		return errors.New("unknown interruption mode")
	}

	return nil
}

func verifyS04Journal(store ownership.Store) error {
	records, dirty, err := store.Read()
	if err != nil || dirty || len(records) != 2 {
		return fmt.Errorf("journal recovery: %w", err)
	}

	for i := range records {
		if records[i].Cleanup != "verified" {
			return errors.New("cleanup not verified")
		}
	}

	return nil
}

func runS04(boot, trigger string) error {
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT)
	defer cancel()

	bounded, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()

	release, err := ownership.Acquire(bounded, "/state", []ownership.Scope{{Level: ownership.Run, Name: s04Label}})
	if err != nil {
		return err
	}
	defer release()

	debug, err := os.OpenRoot("/sys/kernel/debug")
	if err != nil {
		return err
	}

	defer func() { _ = debug.Close() }()

	groups, err := os.OpenRoot(cgroupRootPath)
	if err != nil {
		return err
	}

	defer func() { _ = groups.Close() }()

	s := setupS04Session(boot, trigger, debug, groups)
	if err := applyS04Session(bounded, &s); err != nil {
		return err
	}

	if err := triggerS04Interruption(ctx, trigger); err != nil {
		return err
	}

	cleanup, done := context.WithTimeout(context.Background(), 5*time.Second)
	defer done()

	if err := s.Restore(cleanup); err != nil {
		return err
	}

	return verifyS04Journal(s.Store)
}

func activeMode(data []byte) string {
	active := ""

	for _, v := range strings.Fields(string(data)) {
		if strings.HasPrefix(v, "(") && strings.HasSuffix(v, ")") {
			active = strings.Trim(v, "()")
		}
	}

	return active
}

func restoreS04Baseline(path, original string) {
	// #nosec G703 -- path is the fixed guest scheduler debugfs control.
	if err := os.WriteFile(path, []byte(original+"\n"), 0); err != nil {
		fail("S04 final restore: %v", err)
	}

	v, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(v), "("+original+")") {
		fail("S04 final baseline verification failed")
	}
}

func checkS04Child(kind, boot, path, other string, before []byte) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	// #nosec G204 -- initPath is fixed and kind comes from the fixed child-mode list.
	cmd := exec.CommandContext(ctx, initPath, "--"+kind, boot)
	output, e := cmd.CombinedOutput()

	cancel()

	if e != nil {
		fail("%s child: %v %s", kind, e, output)
	}

	current, e := os.ReadFile(path)
	must(e)

	if !strings.Contains(string(current), "(tasks)") {
		fail("%s mode not restored: %q", kind, current)
	}

	if _, e = os.Stat("/sys/fs/cgroup/" + ownedGroup); !os.IsNotExist(e) {
		fail("%s owned cgroup remains", kind)
	}

	after, e := os.ReadFile(filepath.Join(other, "cgroup.procs"))
	must(e)

	if !bytes.Equal(before, after) {
		fail("%s unrelated cgroup changed", kind)
	}

	fmt.Printf("KVM-PASS %s\n", strings.ToUpper(kind))
}

func s04Check(boot string) {
	path := cgroupModePath

	initial, e := os.ReadFile(path)
	if os.IsNotExist(e) {
		fmt.Println("KVM-SKIP S04 scheduler unavailable")
		return
	}

	must(e)

	original := activeMode(initial)
	if original == "" {
		fail("S04 baseline unreadable")
	}

	must(os.WriteFile(path, []byte("tasks\n"), 0))
	defer restoreS04Baseline(path, original)

	other := "/sys/fs/cgroup/k8labs-s04-unrelated"
	must(os.Mkdir(other, 0o755))
	before, e := os.ReadFile(filepath.Join(other, "cgroup.procs"))
	must(e)

	for _, kind := range []string{s04Label, "g04"} {
		checkS04Child(kind, boot, path, other, before)
	}

	must(os.Remove(other))
}

func ginkgoCheck(boot string) {
	modePath := cgroupModePath
	baseline, e := os.ReadFile(modePath)
	must(e)

	other := "/sys/fs/cgroup/k8labs-ginkgo-unrelated"
	must(os.Mkdir(other, 0o755))
	before, e := os.ReadFile(filepath.Join(other, "cgroup.procs"))
	must(e)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "/ginkgo-test", "-test.v")
	cmd.Env = []string{"K8LABS_GINKGO_GUEST=1"}
	out, err := cmd.CombinedOutput()

	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 || ctx.Err() != nil {
		fail("Ginkgo timeout test returned unexpected status: %v", err)
	}

	for _, marker := range []string{"GINKGO-WORKER-ACTIVE", "GINKGO-CLEANUP-VERIFIED run=g04-timeout-run-01 key=restore/g04-timeout-run-01 boot=" + boot, "GINKGO-LEASE-RELEASED", "GINKGO-EXPECTED-TIMEOUT"} {
		if !strings.Contains(string(out), marker) {
			fail("Ginkgo missing marker %s", marker)
		}
	}

	if _, e = os.Stat("/sys/fs/cgroup/k8labs-ginkgo-owned"); !os.IsNotExist(e) {
		fail("Ginkgo owned group remains")
	}

	after, e := os.ReadFile(filepath.Join(other, "cgroup.procs"))
	must(e)

	if !bytes.Equal(before, after) {
		fail("Ginkgo unrelated group changed")
	}

	mode, e := os.ReadFile(modePath)
	must(e)

	if !bytes.Equal(mode, baseline) {
		fail("Ginkgo changed scheduler baseline")
	}

	must(os.Remove(other))
	fmt.Println("KVM-PASS GINKGO-TIMEOUT")
}
