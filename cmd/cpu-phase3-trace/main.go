// cpu-phase3-trace collects bounded global CFS bandwidth kprobe events.
// Events are not attributed to a cgroup and do not measure throttle duration.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

const (
	maxOutput = 8 << 20
	program   = `BEGIN { printf("K8LABS_CFS_V1\n"); }
kprobe:throttle_cfs_rq_work { printf("throttle_work,%%llu,%%d\n", nsecs, pid); }
kprobe:unthrottle_cfs_rq { printf("unthrottle,%%llu,%%d\n", nsecs, pid); }
interval:s:%d { exit(); }
END { printf("K8LABS_CFS_END\n"); }`
)

type event struct {
	Kind      string `json:"kind"`
	Timestamp uint64 `json:"timestamp_ns"`
	PID       uint32 `json:"current_pid"`
}
type result struct {
	Scope         string  `json:"scope"`
	Qualification string  `json:"qualification"`
	Events        []event `json:"events"`
	Throttles     int     `json:"throttle_work_count"`
	Unthrottles   int     `json:"unthrottle_count"`
}

func parseEventLine(line string) (event, error) {
	p := strings.Split(line, ",")
	if len(p) != 3 || (p[0] != "throttle_work" && p[0] != "unthrottle") {
		return event{}, errors.New("invalid trace event")
	}

	ts, err := strconv.ParseUint(p[1], 10, 64)
	if err != nil || ts == 0 {
		return event{}, errors.New("invalid event timestamp")
	}

	pid, err := strconv.ParseUint(p[2], 10, 32)
	if err != nil {
		return event{}, errors.New("invalid event PID")
	}

	return event{Kind: p[0], Timestamp: ts, PID: uint32(pid)}, nil
}

func applyTraceEvent(r *result, line string) error {
	ev, err := parseEventLine(line)
	if err != nil {
		return err
	}

	r.Events = append(r.Events, ev)
	if len(r.Events) > 200000 {
		return errors.New("too many trace events")
	}

	if ev.Kind == "throttle_work" {
		r.Throttles++
	} else {
		r.Unthrottles++
	}

	return nil
}

func traceFraming(line string, begun, ended *bool) (bool, error) {
	if line == "" {
		return true, nil
	}

	if line == "K8LABS_CFS_V1" && !*begun && !*ended {
		*begun = true
		return true, nil
	}

	if line == "K8LABS_CFS_END" && *begun && !*ended {
		*ended = true
		return true, nil
	}

	if !*begun || *ended {
		return true, errors.New("unexpected trace framing")
	}

	return false, nil
}

func parse(raw []byte) (result, error) {
	r := result{
		Scope:         "global kernel kprobes",
		Qualification: "unqualified; no cgroup attribution, duration or loss proof",
		Events:        []event{},
	}
	if len(raw) > maxOutput {
		return r, errors.New("trace output too large")
	}

	scan := bufio.NewScanner(bytes.NewReader(raw))
	scan.Buffer(make([]byte, 1024), 4096)

	begun, ended := false, false

	for scan.Scan() {
		line := strings.TrimSpace(scan.Text())

		handled, err := traceFraming(line, &begun, &ended)
		if err != nil {
			return r, err
		}

		if handled {
			continue
		}

		if err := applyTraceEvent(&r, line); err != nil {
			return r, err
		}
	}

	if err := scan.Err(); err != nil {
		return r, err
	}

	if !begun || !ended {
		return r, errors.New("incomplete trace")
	}

	return r, nil
}

type runner interface {
	Run(context.Context, string, string, string) ([]byte, error)
}
type bounded struct {
	buf      bytes.Buffer
	overflow bool
}

func (b *bounded) Write(p []byte) (int, error) {
	n := len(p)

	remain := maxOutput - b.buf.Len()
	if len(p) > remain {
		b.overflow = true
		p = p[:remain]
	}

	_, _ = b.buf.Write(p)

	return n, nil
}

type execRunner struct{}

func (execRunner) Run(ctx context.Context, binary, digest, script string) (output []byte, err error) {
	raw, err := evidencefile.Read(binary, 64<<20)
	if err != nil {
		return nil, err
	}

	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != digest {
		return nil, errors.New("bpftrace digest mismatch")
	}

	fd, err := unix.MemfdCreate("approved-bpftrace", unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
	if err != nil {
		return nil, err
	}

	f := os.NewFile(uintptr(fd), "bpftrace")
	defer func() { err = errors.Join(err, f.Close()) }()

	if err := f.Chmod(0o700); err != nil {
		return nil, err
	}

	if _, err = f.Write(raw); err != nil {
		return nil, err
	}

	if _, err = unix.FcntlInt(f.Fd(), unix.F_ADD_SEALS, unix.F_SEAL_WRITE|unix.F_SEAL_SHRINK|unix.F_SEAL_GROW|unix.F_SEAL_SEAL); err != nil {
		return nil, err
	}

	cmd := exec.CommandContext(ctx, "/proc/self/fd/3", "-q", "-e", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}

		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = 2 * time.Second
	cmd.ExtraFiles = []*os.File{f}

	var stdout, stderr bounded

	cmd.Stdout = &stdout

	cmd.Stderr = &stderr
	if err = cmd.Run(); err != nil {
		return nil, fmt.Errorf("bpftrace failed or timed out: %w", err)
	}

	return checkedOutput(&stdout, &stderr)
}

func checkedOutput(stdout, stderr *bounded) ([]byte, error) {
	if stdout.overflow || stderr.overflow {
		return nil, errors.New("bpftrace output exceeded limit")
	}

	if stderr.buf.Len() != 0 {
		return nil, errors.New("bpftrace reported diagnostics or possible event loss")
	}

	return stdout.buf.Bytes(), nil
}

func validTraceDigest(digest string) bool {
	d, err := hex.DecodeString(digest)
	return len(d) == 32 && err == nil && strings.ToLower(digest) == digest
}

func validTraceHarnessOptions(binary, digest string, duration, narg int, confirm bool, r runner) bool {
	return narg == 0 && confirm && filepath.IsAbs(binary) && filepath.Clean(binary) == binary &&
		validTraceDigest(digest) &&
		duration >= 1 && duration <= 120 &&
		r != nil
}

func run(ctx context.Context, args []string, out io.Writer, r runner) error {
	f := flag.NewFlagSet("cpu-phase3-trace", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	binary := f.String("binary", "", "absolute bpftrace binary")
	digest := f.String("sha256", "", "approved binary SHA256")
	duration := f.Int("duration", 0, "seconds 1-120")

	confirm := f.Bool("confirm-global-kprobes", false, "authorize global kprobe capture")
	if err := f.Parse(args); err != nil {
		return err
	}

	if !validTraceHarnessOptions(*binary, *digest, *duration, f.NArg(), *confirm, r) {
		return errors.New("explicit global capture, absolute pinned bpftrace and duration 1-120 required")
	}

	boundedCtx, cancel := context.WithTimeout(ctx, time.Duration(*duration+10)*time.Second)
	defer cancel()

	if err := boundedCtx.Err(); err != nil {
		return err
	}

	raw, err := r.Run(boundedCtx, *binary, *digest, fmt.Sprintf(program, *duration))
	if err != nil {
		return err
	}

	if err := boundedCtx.Err(); err != nil {
		return err
	}

	res, err := parse(raw)
	if err != nil {
		return err
	}

	return json.NewEncoder(out).Encode(res)
}
func main() { os.Exit(mainExit()) }

func mainExit() int {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	if err := run(ctx, os.Args[1:], os.Stdout, execRunner{}); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Println(
				"Usage: cpu-phase3-trace --binary /absolute/bpftrace --sha256 HASH --duration 1..120 --confirm-global-kprobes",
			)

			return 0
		}

		fmt.Fprintln(os.Stderr, err)

		return 1
	}

	return 0
}
