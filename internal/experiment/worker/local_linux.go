//go:build linux

package worker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

// Attacher must move the waiting process into the exact owned cgroup and
// confirm membership before returning. No production attacher is provided.
type Attacher interface {
	Attach(context.Context, string, int) error
}

// DescendantFencer terminates and verifies every task in one owned group.
// It must stay bound to the held ownership fence and current boot identity.
type DescendantFencer interface {
	FenceGroup(context.Context, string) error
	GroupEmpty(context.Context, string) (bool, error)
}

// LocalBackend runs reviewed, digest-pinned single-process C workloads. The
// private lock is inherited by every child and must never be explicitly
// unlocked; it survives supervisor death until all children have exited.
type LocalBackend struct {
	root     string
	approved map[string]ApprovedWorkload
	attach   Attacher
	lock     *os.File
	mu       sync.Mutex
	active   int
	closed   bool
}

// ApprovedWorkload binds a reviewed single-process workload kind to its digest.
type ApprovedWorkload struct{ Kind, SHA256 string }

func NewLocalBackend(root string, approved map[string]ApprovedWorkload, attach Attacher) (*LocalBackend, error) {
	if err := privateDir(root); err != nil {
		return nil, err
	}

	if nilValue(attach) || len(approved) == 0 {
		return nil, errors.New("missing attacher or approved binaries")
	}

	copyMap := make(map[string]ApprovedWorkload, len(approved))
	if err := validateApprovedPrograms(approved, attach, copyMap); err != nil {
		return nil, err
	}

	fd, err := unix.Open(
		filepath.Join(root, ".workers.lock"),
		unix.O_CREAT|unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW,
		0o600,
	)
	if err != nil {
		return nil, err
	}

	lock := os.NewFile(uintptr(fd), "worker-lock")
	if err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = lock.Close()
		return nil, err
	}

	return &LocalBackend{root: root, approved: copyMap, attach: attach, lock: lock}, nil
}

func validateApprovedPrograms(
	approved map[string]ApprovedWorkload,
	attach Attacher,
	copyMap map[string]ApprovedWorkload,
) error {
	for path, spec := range approved {
		digest := spec.SHA256
		if !filepath.IsAbs(path) || filepath.Clean(path) != path || len(digest) != 64 {
			return errors.New("invalid approved binary")
		}

		if _, err := hex.DecodeString(digest); err != nil || strings.ToLower(digest) != digest {
			return errors.New("invalid binary digest")
		}

		switch spec.Kind {
		case fieldCpu, workloadWakeup, modePeriodic, workloadPingpong:
		case workloadChurn:
			if _, ok := attach.(DescendantFencer); !ok {
				return errors.New("churn requires descendant fencing")
			}
		default:
			return errors.New("unsupported approved workload kind")
		}

		copyMap[path] = spec
	}

	return nil
}

func (b *LocalBackend) ownedPath(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && filepath.Dir(path) == b.root &&
		filepath.Base(path) != ".workers.lock"
}

func (b *LocalBackend) Allows(kind string) bool {
	switch kind {
	case fieldCpu, workloadWakeup, modePeriodic, workloadPingpong:
		return true
	case workloadChurn:
		_, ok := b.attach.(DescendantFencer)
		return ok
	}

	return false
}

type sealedWorkload struct {
	source *os.File
	sealed *os.File
}

func (w sealedWorkload) close() {
	if w.sealed != nil {
		_ = w.sealed.Close()
	}

	if w.source != nil {
		_ = w.source.Close()
	}
}

func (b *LocalBackend) Start(ctx context.Context, group, kind string, args []string) (Process, error) {
	approved, output, err := validateStartCommand(b, ctx, group, kind, args)
	if err != nil {
		return nil, err
	}

	workload, err := openSealedWorkload(args[0], approved.SHA256)
	defer workload.close()

	if err != nil {
		return nil, err
	}

	return b.launchProcess(ctx, group, kind, args, output, workload)
}

func validateStartCommand(
	b *LocalBackend,
	ctx context.Context,
	group, kind string,
	args []string,
) (ApprovedWorkload, string, error) {
	approved, err := validateWorkloadCommand(b, ctx, group, kind, args)
	if err != nil {
		return ApprovedWorkload{}, "", err
	}

	seen := map[string]bool{}

	output, barrier, err := parseWorkloadArguments(b, args, seen)
	if err != nil {
		return ApprovedWorkload{}, "", err
	}

	if err := validateWorkloadPaths(seen, output, barrier); err != nil {
		return ApprovedWorkload{}, "", err
	}

	return approved, output, nil
}

func openSealedWorkload(path, digest string) (sealedWorkload, error) {
	source, info, err := openApprovedSource(path)
	if err != nil {
		return sealedWorkload{}, err
	}

	workload := sealedWorkload{source: source}

	sealed, err := sealWorkloadCopy(source, info, digest)
	if err != nil {
		return workload, err
	}

	workload.sealed = sealed

	return workload, nil
}

func openApprovedSource(path string) (*os.File, os.FileInfo, error) {
	binaryFD, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}

	source := os.NewFile(uintptr(binaryFD), "approved-workload")

	info, err := source.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = source.Close()
		return nil, nil, errors.New("invalid binary")
	}

	if info.Size() <= 0 || info.Size() > 128<<20 {
		_ = source.Close()
		return nil, nil, errors.New("invalid binary size")
	}

	return source, info, nil
}

func sealWorkloadCopy(source *os.File, info os.FileInfo, digest string) (*os.File, error) {
	memfd, err := unix.MemfdCreate("k8labs-reviewed-workload", unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
	if err != nil {
		return nil, err
	}

	f := os.NewFile(uintptr(memfd), "sealed-workload")
	h := sha256.New()

	count, err := io.Copy(io.MultiWriter(h, f), io.LimitReader(source, 128<<20+1))
	if err != nil {
		_ = f.Close()
		return nil, err
	}

	if count != info.Size() || count > 128<<20 {
		_ = f.Close()
		return nil, errors.New("binary changed during copy")
	}

	if _, err = unix.FcntlInt(f.Fd(), unix.F_ADD_SEALS, unix.F_SEAL_WRITE|unix.F_SEAL_GROW|unix.F_SEAL_SHRINK|unix.F_SEAL_SEAL); err != nil {
		_ = f.Close()
		return nil, err
	}

	if _, err = f.Seek(0, io.SeekStart); err != nil {
		_ = f.Close()
		return nil, err
	}

	if hex.EncodeToString(h.Sum(nil)) != digest {
		_ = f.Close()
		return nil, errors.New("workload digest mismatch")
	}

	return f, nil
}

func (b *LocalBackend) launchProcess(
	ctx context.Context,
	group, kind string,
	args []string,
	output string,
	workload sealedWorkload,
) (Process, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.closed {
		return nil, errors.New("backend closed")
	}

	cmd := exec.Command(
		"/proc/self/fd/3",
		args[1:]...) // #nosec G204 -- The executable descriptor is digest checked and arguments were validated above.
	cmd.ExtraFiles = []*os.File{workload.sealed, b.lock}

	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	if err := cmd.Start(); err != nil {
		return nil, err
	}

	pidfd, err := unix.PidfdOpen(cmd.Process.Pid, 0)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()

		return nil, err
	}

	if err = b.attach.Attach(ctx, group, cmd.Process.Pid); err != nil {
		_ = unix.PidfdSendSignal(pidfd, unix.SIGKILL, nil, 0)
		_ = cmd.Wait()
		_ = unix.Close(pidfd)

		return nil, err
	}

	p := &localProcess{
		cmd:         cmd,
		pidfd:       pidfd,
		output:      output,
		done:        make(chan struct{}),
		backend:     b,
		group:       group,
		descendants: kind == workloadChurn,
	}
	b.active++

	go p.reap()

	return p, nil
}

func validateWorkloadCommand(
	b *LocalBackend,
	ctx context.Context,
	group, kind string,
	args []string,
) (ApprovedWorkload, error) {
	if _, ok := ctx.Deadline(); !ok {
		return ApprovedWorkload{}, errors.New("workload requires deadline")
	}

	if err := ctx.Err(); err != nil {
		return ApprovedWorkload{}, err
	}

	if !b.Allows(kind) {
		return ApprovedWorkload{}, errors.New("workload requires descendant-aware fencing")
	}

	if !token.MatchString(group) || len(args) < 3 || len(args)%2 == 0 {
		return ApprovedWorkload{}, errors.New("invalid workload command")
	}

	approved, ok := b.approved[args[0]]
	if !ok || approved.Kind != kind {
		return ApprovedWorkload{}, errors.New("binary not approved")
	}

	return approved, nil
}

func validateWorkloadPaths(seen map[string]bool, output, barrier string) error {
	if output == "" || !seen[waitFileFlag] {
		return errors.New("missing workload output or barrier")
	}

	if output == barrier {
		return errors.New("output and barrier must be distinct")
	}

	if _, err := os.Lstat(output); !errors.Is(err, os.ErrNotExist) {
		return errors.New("output already exists or inaccessible")
	}

	if _, err := os.Lstat(barrier); !errors.Is(err, os.ErrNotExist) {
		return errors.New("barrier already exists or inaccessible")
	}

	return nil
}

func parseWorkloadArguments(b *LocalBackend, args []string, seen map[string]bool) (output, barrier string, err error) {
	for i := 1; i+1 < len(args); i += 2 {
		key, value := args[i], args[i+1]
		if seen[key] {
			return "", "", errors.New("duplicate workload argument")
		}

		seen[key] = true
		switch key {
		case "--output":
			output = value
			if !b.ownedPath(value) {
				return "", "", errors.New("output outside attempt")
			}
		case waitFileFlag:
			barrier = value
			if !b.ownedPath(value) {
				return "", "", errors.New("barrier outside attempt")
			}
		case valueThreads,
			durationFlag,
			"--interval-us",
			"--period-us",
			burnUsFlag,
			"--rate",
			"--work-us",
			"--pin",
			"--pin-cpu":
			if value == "" || strings.ContainsAny(value, "\x00\r\n") {
				return "", "", errors.New("invalid argument value")
			}
		default:
			return "", "", errors.New("unknown workload argument")
		}
	}

	return output, barrier, nil
}

func (b *LocalBackend) Release(ctx context.Context, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	if !b.ownedPath(path) {
		return errors.New("barrier outside attempt")
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	if b.closed {
		return errors.New("backend closed")
	}

	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}

	if err = f.Sync(); err != nil {
		_ = f.Close()
		return err
	}

	return f.Close()
}

func (b *LocalBackend) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.closed {
		return nil
	}

	if b.active != 0 {
		return errors.New("workloads remain active")
	}

	b.closed = true

	return b.lock.Close()
}

// Idle reports whether all child handles have been reaped and released.
func (b *LocalBackend) Idle() bool { b.mu.Lock(); defer b.mu.Unlock(); return b.active == 0 }

type localProcess struct {
	cmd         *exec.Cmd
	pidfd       int
	output      string
	done        chan struct{}
	backend     *LocalBackend
	group       string
	descendants bool
	err         error
	once        sync.Once
	mu          sync.Mutex
	fenceMu     sync.Mutex
	fenced      bool
}

func (p *localProcess) reap() { p.err = p.cmd.Wait(); close(p.done) }
func (p *localProcess) finish() {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.once.Do(func() { _ = unix.Close(p.pidfd); p.backend.mu.Lock(); p.backend.active--; p.backend.mu.Unlock() })
}

func (p *localProcess) Wait(ctx context.Context) ([]byte, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-p.done:
	}

	if p.err != nil {
		return nil, p.err
	}

	if p.descendants {
		p.fenceMu.Lock()

		empty, err := p.backend.attach.(DescendantFencer).GroupEmpty(ctx, p.group)
		if err == nil && empty {
			p.fenced = true
		}
		p.fenceMu.Unlock()

		if err != nil {
			return nil, err
		}

		if !empty {
			return nil, errors.New("descendants remain in group")
		}
	}

	return readProcessOutput(p)
}

func readProcessOutput(p *localProcess) ([]byte, error) {
	p.finish()

	fd, err := unix.Open(p.output, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}

	f := os.NewFile(uintptr(fd), "workload-output")
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("invalid output")
	}

	data, err := io.ReadAll(io.LimitReader(f, 1<<20+1))
	if err != nil {
		return nil, err
	}

	if len(data) > 1<<20 {
		return nil, errors.New("output too large")
	}

	return data, nil
}

func (p *localProcess) Stop(ctx context.Context) error {
	p.mu.Lock()
	select {
	case <-p.done:
		p.mu.Unlock()
		return p.fenceAndFinish(ctx)
	default:
	}

	err := unix.PidfdSendSignal(p.pidfd, unix.SIGKILL, nil, 0)
	p.mu.Unlock()

	if err != nil && !errors.Is(err, unix.ESRCH) {
		return fmt.Errorf("signal workload: %w", err)
	}

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-p.done:
		return p.fenceAndFinish(ctx)
	}
}

func (p *localProcess) fenceAndFinish(ctx context.Context) error {
	p.fenceMu.Lock()
	defer p.fenceMu.Unlock()

	if p.descendants && !p.fenced {
		f := p.backend.attach.(DescendantFencer)
		if err := f.FenceGroup(ctx, p.group); err != nil {
			return err
		}

		empty, err := f.GroupEmpty(ctx, p.group)
		if err != nil {
			return err
		}

		if !empty {
			return errors.New("descendants remain after fencing")
		}

		p.fenced = true
	}

	p.finish()

	return nil
}
