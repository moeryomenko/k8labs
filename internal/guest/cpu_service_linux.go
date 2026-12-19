//go:build linux

package guest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

var (
	safeID    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	safeToken = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

type cpuRecord struct {
	Identity Identity    `json:"identity"`
	Manifest CPUManifest `json:"manifest"`
}

// CPUService requires a private, pre-created state root and a locally approved
// binary digest. Launch must start a detached helper running Monitor(token).
type CPUService struct {
	Root, Binary, ApprovedDigest string
	Launch                       func(string) error
	Now                          func() time.Time
}

func (s CPUService) token(id Identity) (string, error) {
	if !safeID.MatchString(id.RunID) || !safeID.MatchString(id.AttemptID) || !safeID.MatchString(id.OperationID) ||
		!safeID.MatchString(id.BootID) {
		return "", errors.New("invalid operation identity")
	}

	b, _ := json.Marshal(id)
	sum := sha256.Sum256(b)

	return hex.EncodeToString(sum[:]), nil
}

func (s CPUService) dir(token string) (string, error) {
	if !filepath.IsAbs(s.Root) || !filepath.IsAbs(s.Binary) || !safeToken.MatchString(token) {
		return "", errors.New("invalid CPU service configuration")
	}

	return filepath.Join(s.Root, token), nil
}

func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}

	return errors.Join(f.Sync(), f.Close())
}

func createRecord(path string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}

	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}

	if _, err = f.Write(data); err != nil {
		_ = f.Close()
		return err
	}

	if err = f.Sync(); err != nil {
		_ = f.Close()
		return err
	}

	if err := f.Close(); err != nil {
		return err
	}

	return syncDir(filepath.Dir(path))
}

func readJSON(path string, v any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	b, err := io.ReadAll(io.LimitReader(f, 1<<20+1))
	if err != nil {
		return err
	}

	if len(b) > 1<<20 {
		return errors.New("state file too large")
	}

	return json.Unmarshal(b, v)
}

func (s CPUService) Handle(ctx context.Context, r Request) (string, error) {
	token, dir, err := s.requestLocation(r)
	if err != nil {
		return "", err
	}

	if err := validateCPUServiceRequest(s, ctx, r); err != nil {
		return "", err
	}

	if r.Method == Prepare {
		if err := validateCPURequest(s, r, dir); err != nil {
			return "", err
		}

		return "prepared", nil
	}

	rec, err := s.loadRecord(dir, r)
	if err != nil {
		return "", err
	}

	return s.dispatch(ctx, r, token, dir, &rec)
}

func (s CPUService) requestLocation(r Request) (token, dir string, err error) {
	token, err = s.token(r.Identity)
	if err != nil {
		return "", "", err
	}

	dir, err = s.dir(token)
	if err != nil {
		return "", "", err
	}

	return token, dir, nil
}

func (s CPUService) loadRecord(dir string, r Request) (cpuRecord, error) {
	var rec cpuRecord
	if err := readJSON(filepath.Join(dir, "record.json"), &rec); err != nil {
		return cpuRecord{}, err
	}

	if rec.Identity != r.Identity || rec.Manifest.BinarySHA256 != s.ApprovedDigest {
		return cpuRecord{}, errors.New("prepared identity changed")
	}

	if r.CPU != nil {
		return cpuRecord{}, errors.New("manifest allowed only at prepare")
	}

	return rec, nil
}

func (s CPUService) dispatch(ctx context.Context, r Request, token, dir string, rec *cpuRecord) (string, error) {
	switch r.Method {
	case Inspect:
		return inspectCPUState(s, dir, rec)
	case Start:
		return prepareCPUStart(s, token, dir, rec)
	case Collect:
		return verifyWorkerCompletion(dir, rec)
	case Stop, Restore:
		return s.finish(ctx, r.Method, dir)
	default:
		return "", errors.New("unsupported CPU method")
	}
}

func (s CPUService) finish(ctx context.Context, method Method, dir string) (string, error) {
	if err := s.stop(ctx, dir); err != nil {
		return "", err
	}

	if method == Restore {
		if err := createRecord(filepath.Join(dir, "restored"), true); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}

		return "restored", nil
	}

	return "stopped", nil
}

func validateCPUServiceRequest(s CPUService, ctx context.Context, r Request) error {
	if s.Now == nil {
		return errors.New("missing clock")
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	if err := r.Validate(s.Now()); err != nil {
		return err
	}

	boot, e := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if e != nil {
		return e
	}

	if strings.TrimSpace(string(boot)) != r.Identity.BootID {
		return errors.New("boot identity changed")
	}

	return nil
}

func verifyWorkerCompletion(dir string, rec *cpuRecord) (string, error) {
	if err := ensureRegular(filepath.Join(dir, "complete")); err != nil {
		return "", err
	}

	for i := range rec.Manifest.Workers {
		p := filepath.Join(dir, fmt.Sprintf("worker-%03d.json", i))

		var data map[string]any
		if err := readJSON(p, &data); err != nil {
			return "", err
		}

		if len(data) == 0 {
			return "", errors.New("empty worker result")
		}
	}

	return "complete", nil
}

func inspectCPUState(s CPUService, dir string, rec *cpuRecord) (string, error) {
	for _, name := range []string{"restored", "complete", statusStarted} {
		ok, e := present(filepath.Join(dir, name))
		if e != nil {
			return "", e
		}

		if ok {
			if name == statusStarted && !rec.Manifest.Expires.After(s.Now()) {
				return "invalid", nil
			}

			return name, nil
		}
	}

	return "prepared", nil
}

func prepareCPUStart(s CPUService, token, dir string, rec *cpuRecord) (string, error) {
	var baseline struct {
		NoWorkers     bool `json:"no_workers"`
		BarrierAbsent bool `json:"barrier_absent"`
	}
	if err := readJSON(filepath.Join(dir, "baseline.json"), &baseline); err != nil || !baseline.NoWorkers ||
		!baseline.BarrierAbsent {
		return "", errors.New("missing verified baseline")
	}

	if s.Launch == nil {
		return "", errors.New("missing supervisor launcher")
	}

	if err := rec.Manifest.Validate(s.Now()); err != nil {
		return "", err
	}

	if err := ensureAbsent(filepath.Join(dir, "stop")); err != nil {
		return "", err
	}

	if err := createRecord(filepath.Join(dir, statusStarted), struct {
		Started bool `json:"started"`
	}{true}); err != nil {
		return "", err
	}

	if err := s.Launch(token); err != nil {
		return "", err
	}

	return statusStarted, nil
}

func validateCPURequest(s CPUService, r Request, dir string) error {
	if r.CPU == nil {
		return errors.New("missing CPU manifest")
	}

	if err := r.CPU.Validate(s.Now()); err != nil {
		return err
	}

	if r.CPU.BinarySHA256 != s.ApprovedDigest || s.ApprovedDigest == "" {
		return errors.New("unapproved binary")
	}

	if err := verifyCPUBinary(s, r, dir); err != nil {
		return err
	}

	if e := syncDir(dir); e != nil {
		return e
	}

	return nil
}

func verifyCPUBinary(s CPUService, r Request, dir string) error {
	f, e := os.Open(s.Binary)
	if e != nil {
		return e
	}

	h := sha256.New()
	_, e = io.Copy(h, f)
	_ = f.Close()

	if e != nil {
		return e
	}

	if hex.EncodeToString(h.Sum(nil)) != s.ApprovedDigest {
		return errors.New("binary digest mismatch")
	}

	if e := os.Mkdir(dir, 0o700); e != nil {
		return e
	}

	if e := syncDir(s.Root); e != nil {
		return e
	}

	record := cpuRecord{r.Identity, *r.CPU}
	if e := createRecord(filepath.Join(dir, "record.json"), record); e != nil {
		return e
	}

	lease, e := acquireWorkers(dir)
	if e != nil {
		return e
	}

	if e = createRecord(filepath.Join(dir, "baseline.json"), struct {
		NoWorkers     bool `json:"no_workers"`
		BarrierAbsent bool `json:"barrier_absent"`
	}{true, true}); e != nil {
		_ = lease.Close()
		return e
	}

	if e := lease.Close(); e != nil {
		return e
	}

	return nil
}
func exists(path string) bool { _, err := os.Lstat(path); return err == nil }
func (s CPUService) stop(ctx context.Context, dir string) error {
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("stop requires deadline")
	}

	if err := createRecord(filepath.Join(dir, "stop"), true); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}

	for {
		if err := ctx.Err(); err != nil {
			return err
		}

		done, err := awaitWorkers(ctx, dir)
		if err != nil {
			return err
		}

		if done {
			return nil
		}
	}
}

func awaitWorkers(ctx context.Context, dir string) (bool, error) {
	lease, err := acquireWorkers(dir)
	if err == nil {
		return true, stopWithLease(dir, lease)
	}

	if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EAGAIN) {
		return false, err
	}

	if err := fenceMonitor(dir); err != nil {
		return false, err
	}

	timer := time.NewTimer(20 * time.Millisecond)
	select {
	case <-ctx.Done():
		timer.Stop()
		return false, ctx.Err()
	case <-timer.C:
		return false, nil
	}
}

func stopWithLease(dir string, lease *os.File) error {
	if err := os.Remove(filepath.Join(dir, "start")); err != nil && !errors.Is(err, os.ErrNotExist) {
		_ = lease.Close()
		return err
	}

	err := syncDir(dir)
	_ = lease.Close()

	return err
}

func fenceMonitor(dir string) error {
	var id ProcessIdentity
	if err := readJSON(filepath.Join(dir, "monitor.json"), &id); err == nil {
		if err := Fence(id); err != nil && !errors.Is(err, unix.ESRCH) && !errors.Is(err, os.ErrNotExist) {
			return err
		}

		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	return nil
}

// Monitor is run by a detached helper. The inherited worker lease remains held
// by each child after a supervisor crash, so restoration waits for all exits.
func (s CPUService) Monitor(ctx context.Context, token string) error {
	dir, err := s.dir(token)
	if err != nil {
		return err
	}

	var rec cpuRecord
	if err := readJSON(filepath.Join(dir, "record.json"), &rec); err != nil {
		return err
	}

	expected, err := s.token(rec.Identity)
	if err != nil || expected != token {
		return errors.New("invalid monitor identity")
	}

	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return err
	}

	if strings.TrimSpace(string(boot)) != rec.Identity.BootID {
		return errors.New("boot changed")
	}

	if err := ensureRegular(filepath.Join(dir, statusStarted)); err != nil {
		return err
	}

	lease, err := acquireWorkers(dir)
	if err != nil {
		return err
	}

	return monitorCPUWorkers(s, ctx, dir, &rec, lease)
}

func monitorCPUWorkers(s CPUService, ctx context.Context, dir string, rec *cpuRecord, lease *os.File) error {
	defer func() { _ = lease.Close() }()

	var baseline struct {
		NoWorkers     bool `json:"no_workers"`
		BarrierAbsent bool `json:"barrier_absent"`
	}
	if err := readJSON(filepath.Join(dir, "baseline.json"), &baseline); err != nil || !baseline.NoWorkers ||
		!baseline.BarrierAbsent {
		return errors.New("missing verified baseline")
	}

	if err := ensureAbsent(filepath.Join(dir, "stop")); err != nil {
		return err
	}

	if err := createRecord(filepath.Join(dir, "monitor-claimed"), true); err != nil {
		return err
	}

	id, err := ObserveProcess(os.Getpid())
	if err != nil {
		return err
	}

	if err := createRecord(filepath.Join(dir, "monitor.json"), id); err != nil {
		return err
	}

	if err := ensureAbsent(filepath.Join(dir, "stop")); err != nil {
		return err
	}

	ctx, cancel := context.WithDeadline(ctx, rec.Manifest.Expires)
	defer cancel()

	err = runCPUBlockHeld(ctx, s.Binary, s.ApprovedDigest, dir, rec.Manifest, lease)
	if err != nil {
		return err
	}

	return createRecord(filepath.Join(dir, "complete"), true)
}

// Evidence returns the measured C worker output verbatim with checksums. It
// never accepts a partial or unverified attempt.
func (s CPUService) Evidence(ctx context.Context, r Request) ([]Artifact, error) {
	if r.Method != Collect {
		return nil, errors.New("evidence requires collect")
	}

	if _, err := s.Handle(ctx, r); err != nil {
		return nil, err
	}

	token, err := s.token(r.Identity)
	if err != nil {
		return nil, err
	}

	dir, err := s.dir(token)
	if err != nil {
		return nil, err
	}

	var rec cpuRecord
	if err := readJSON(filepath.Join(dir, "record.json"), &rec); err != nil {
		return nil, err
	}

	out := make([]Artifact, 0, len(rec.Manifest.Workers))
	for i, w := range rec.Manifest.Workers {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		name := fmt.Sprintf("worker-%03d.json", i)

		f, e := os.Open(filepath.Join(dir, name))
		if e != nil {
			return nil, e
		}

		data, e := io.ReadAll(io.LimitReader(f, 8193))
		_ = f.Close()

		if err := parseWorkerEvidence(w, e, data); err != nil {
			return nil, err
		}

		hash := sha256.Sum256(data)
		out = append(out, Artifact{Name: name, SHA256: hex.EncodeToString(hash[:]), Data: data})
	}

	return out, nil
}

func parseWorkerEvidence(w CPUWorker, e error, data []byte) error {
	if e != nil {
		return e
	}

	if len(data) > 8192 {
		return errors.New("worker result too large")
	}

	var parsed struct {
		Threads     int     `json:"threads"`
		Iterations  *uint64 `json:"iterations"`
		Accumulator *uint64 `json:"accumulator"`
	}
	if e = json.Unmarshal(data, &parsed); e != nil || parsed.Threads != w.Threads || parsed.Iterations == nil ||
		parsed.Accumulator == nil {
		return errors.New("invalid worker result")
	}

	return nil
}

func ensureAbsent(path string) error {
	_, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	if err != nil {
		return err
	}

	return errors.New("blocked by existing state")
}

func ensureRegular(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}

	if !info.Mode().IsRegular() {
		return errors.New("invalid state file")
	}

	return nil
}

func present(path string) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}

	if err != nil {
		return false, err
	}

	if !info.Mode().IsRegular() {
		return false, errors.New("invalid state file")
	}

	return true, nil
}
