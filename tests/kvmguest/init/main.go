//go:build linux

// init is the disposable VM's test-only PID 1; it never runs on the host.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/moeryomenko/k8labs/internal/guest"
)

func fail(format string, args ...any) {
	fmt.Printf("KVM-FAIL "+format+"\n", args...)

	_ = unix.Reboot(unix.LINUX_REBOOT_CMD_POWER_OFF)

	for {
		time.Sleep(time.Second)
	}
}

func must(err error) {
	if err != nil {
		fail("%v", err)
	}
}

func call(r guest.Request) (guest.Response, error) {
	return callCgroup(r, -1)
}

func callCgroup(r guest.Request, cgroupFD int) (guest.Response, error) {
	var response guest.Response

	data, e := json.Marshal(r)
	if e != nil {
		return response, e
	}

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "/k8labs-guest")
	if cgroupFD >= 0 {
		cmd.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: cgroupFD}
	}

	cmd.Stdin = bytes.NewReader(data)

	var stdout, stderr bytes.Buffer

	cmd.Stdout = &stdout

	cmd.Stderr = &stderr
	if e = cmd.Run(); e != nil {
		return response, fmt.Errorf("helper: %w: %s", e, stderr.String())
	}

	if e := json.Unmarshal(stdout.Bytes(), &response); e != nil {
		return response, e
	}

	if response.Identity != r.Identity || response.Version != guest.Version {
		return response, fmt.Errorf("response identity mismatch")
	}

	return response, nil
}

func state(r guest.Request, method guest.Method, want string) {
	r.Method = method
	if method != guest.Prepare {
		r.CPU = nil
	}

	out, e := call(r)
	if e != nil || out.State != want {
		fail("%s: state=%q error=%v", method, out.State, e)
	}
}

func attemptDir(id guest.Identity) string {
	b, _ := json.Marshal(id)
	h := sha256.Sum256(b)

	return filepath.Join(string(filepath.Separator), "state", hex.EncodeToString(h[:]))
}

func waitFor(path string, duration time.Duration) {
	until := time.Now().Add(duration)
	for time.Now().Before(until) {
		if _, e := os.Stat(path); e == nil {
			return
		}

		time.Sleep(20 * time.Millisecond)
	}

	fail("timed out waiting for %s", path)
}

func mountCgroup2() bool {
	if e := unix.Mount("cgroup2", cgroupRootPath, "cgroup2", 0, ""); e != nil {
		fmt.Printf("KVM-SKIP cgroup: %v\n", e)
		return false
	}

	return true
}

func cgroupCPUAvailable(root string) bool {
	controllers, e := os.ReadFile(filepath.Join(root, "cgroup.controllers"))
	if e != nil {
		fail("cgroup controllers: %v", e)
	}

	available := false

	for _, name := range strings.Fields(string(controllers)) {
		if name == fieldCpu {
			available = true
		}
	}

	return available
}

func ensureCPUControl(control string) (enabled, ok bool) {
	before, e := os.ReadFile(control)
	must(e)

	for _, name := range strings.Fields(string(before)) {
		if name == fieldCpu {
			enabled = true
		}
	}

	if enabled {
		return true, true
	}

	if e = os.WriteFile(control, []byte("+cpu"), 0); e != nil {
		fmt.Printf("KVM-SKIP cgroup cpu delegation: %v\n", e)
		return false, false
	}

	return false, true
}

func setupCgroupFixture(dir, other string) (original, otherBefore []byte, maxPath string) {
	must(os.Mkdir(dir, 0o755))
	must(os.Mkdir(other, 0o755))
	otherBefore, e := os.ReadFile(filepath.Join(other, "cpu.max"))
	must(e)

	maxPath = filepath.Join(dir, "cpu.max")
	original, e = os.ReadFile(maxPath)
	must(e)
	must(os.WriteFile(maxPath, []byte("100000 100000"), 0))
	got, e := os.ReadFile(maxPath)
	must(e)

	if strings.TrimSpace(string(got)) != "100000 100000" {
		fail("cgroup quota mismatch: %q", got)
	}

	return original, otherBefore, maxPath
}

func verifyCgroupWorkload(dir string) {
	procs, e := os.ReadFile(filepath.Join(dir, "cgroup.procs"))
	must(e)

	if strings.TrimSpace(string(procs)) == "" {
		fail("cgroup has no workload processes")
	}
}

func verifyCgroupRestored(
	dir, other, maxPath, control string,
	enabled bool,
	original, otherBefore []byte,
) {
	procs, e := os.ReadFile(filepath.Join(dir, "cgroup.procs"))
	must(e)

	if strings.TrimSpace(string(procs)) != "" {
		fail("cgroup retains processes: %s", procs)
	}
	// #nosec G703 -- maxPath is the fixed guest qualification cgroup control.
	must(os.WriteFile(maxPath, original, 0))
	got, e := os.ReadFile(maxPath)
	must(e)

	if strings.TrimSpace(string(got)) != strings.TrimSpace(string(original)) {
		fail("cgroup restore mismatch")
	}

	otherAfter, e := os.ReadFile(filepath.Join(other, "cpu.max"))
	must(e)

	if !bytes.Equal(otherBefore, otherAfter) {
		fail("unrelated cgroup changed")
	}

	must(os.Remove(dir))
	must(os.Remove(other))

	if !enabled {
		must(os.WriteFile(control, []byte("-cpu"), 0))
	}
}

func cgroupCheck(newReq func(string, int64, time.Duration) guest.Request) {
	if !mountCgroup2() {
		return
	}

	root := cgroupRootPath
	if !cgroupCPUAvailable(root) {
		fmt.Println("KVM-SKIP cgroup cpu unavailable")
		return
	}

	control := filepath.Join(root, "cgroup.subtree_control")

	enabled, ok := ensureCPUControl(control)
	if !ok {
		return
	}

	dir := filepath.Join(root, "k8labs-qualification")
	other := filepath.Join(root, "k8labs-unrelated")
	original, otherBefore, maxPath := setupCgroupFixture(dir, other)
	r := newReq("cgroup-cancel", 5000, 8*time.Second)
	state(r, guest.Prepare, "prepared")
	r.Method = guest.Start
	r.CPU = nil
	fd, e := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	must(e)
	response, e := callCgroup(r, fd)
	must(unix.Close(fd))

	if e != nil || response.State != "started" {
		fail("cgroup start: %v", e)
	}

	waitFor(filepath.Join(attemptDir(r.Identity), "start"), 4*time.Second)
	verifyCgroupWorkload(dir)
	state(r, guest.Stop, "stopped")
	state(r, guest.Restore, "restored")
	verifyCgroupRestored(dir, other, maxPath, control, enabled, original, otherBefore)
	fmt.Println("KVM-PASS cgroup-restore")
}

func parseSchedulerModes(data []byte) (active, alternate string) {
	known := map[string]bool{"up": true, smpLabel: true, modeConcur: true, maxLabel: true, tasksLabel: true}
	for _, field := range strings.Fields(string(data)) {
		if strings.HasPrefix(field, "(") && strings.HasSuffix(field, ")") {
			active = strings.Trim(field, "()")
		} else if known[field] && alternate == "" {
			alternate = field
		}
	}

	if !known[active] || alternate == "" {
		fail("unknown sched mode format %q", data)
	}

	return active, alternate
}

func verifySchedulerRestore(path, active, alternate string) {
	switched, e := os.ReadFile(path)
	good := e == nil && strings.Contains(string(switched), "("+alternate+")")
	// #nosec G703 -- path is the fixed guest scheduler debugfs control.
	restoreErr := os.WriteFile(path, []byte(active+"\n"), 0)

	restored, readErr := os.ReadFile(path)
	if !good || restoreErr != nil || readErr != nil || !strings.Contains(string(restored), "("+active+")") {
		fail("scheduler switch/restore failed")
	}
}

func schedulerCheck() {
	if e := unix.Mount("debugfs", "/sys/kernel/debug", "debugfs", 0, ""); e != nil {
		fmt.Printf("KVM-SKIP sched-mode: %v\n", e)
		return
	}

	path := cgroupModePath

	data, e := os.ReadFile(path)
	if os.IsNotExist(e) {
		fmt.Println("KVM-SKIP sched-mode unavailable")
		return
	}

	must(e)

	active, alternate := parseSchedulerModes(data)
	// #nosec G703 -- path is the fixed guest scheduler debugfs control.
	if e = os.WriteFile(path, []byte(alternate+"\n"), 0); e != nil {
		fail("switch sched mode: %v", e)
	}

	verifySchedulerRestore(path, active, alternate)
	fmt.Println("KVM-PASS sched-mode-restore")
}

func isChildMode() bool {
	return len(os.Args) == 3 && (os.Args[1] == "--s04" || os.Args[1] == "--g04" || os.Args[1] == s05Flag)
}

func runChild() {
	if err := guardChild(); err != nil {
		fmt.Fprintln(os.Stderr, "refusing guest child:", err)
		os.Exit(2)
	}

	var err error
	if os.Args[1] == s05Flag {
		err = runS05(os.Args[2])
	} else {
		err = runS04(os.Args[2], strings.TrimPrefix(os.Args[1], "--"))
	}

	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func setupGuest() (boot, digest string) {
	for _, p := range []string{"/proc", "/sys", "/dev", "/state", "/etc/k8labs"} {
		must(os.MkdirAll(p, 0o700))
	}

	must(unix.Mount("proc", "/proc", "proc", 0, ""))

	if err := guardCmdline(); err != nil {
		fmt.Fprintln(os.Stderr, "refusing guest command line:", err)
		os.Exit(2)
	}

	must(unix.Mount("sysfs", "/sys", "sysfs", 0, ""))
	must(unix.Mount("devtmpfs", "/dev", "devtmpfs", 0, ""))

	console, e := os.OpenFile("/dev/console", os.O_RDWR, 0)
	if e == nil {
		for i := 0; i < 3; i++ {
			must(unix.Dup2(int(console.Fd()), i))
		}
	}

	bootBytes, e := os.ReadFile("/proc/sys/kernel/random/boot_id")
	must(e)

	boot = strings.TrimSpace(string(bootBytes))
	if boot == "" {
		fail("missing boot ID")
	}

	fmt.Printf("KVM-BOOT %s\n", boot)

	var uts unix.Utsname
	must(unix.Uname(&uts))
	fmt.Printf("KVM-RELEASE %s\n", unix.ByteSliceToString(uts.Release[:]))

	binary, e := os.ReadFile("/cpu_burn")
	must(e)

	sum := sha256.Sum256(binary)
	digest = hex.EncodeToString(sum[:])
	config := fmt.Sprintf(`{"state_root":"/state","cpu_binary":"/cpu_burn","cpu_sha256":%q}`, digest)
	// #nosec G703 -- The guest configuration output path is fixed in the initramfs.
	must(os.WriteFile("/etc/k8labs/guest.json", []byte(config), 0o600))

	return boot, digest
}

func newGuestRequest(boot, digest string) func(string, int64, time.Duration) guest.Request {
	return func(id string, duration int64, expiry time.Duration) guest.Request {
		return guest.Request{
			Version:   guest.Version,
			Method:    guest.Prepare,
			Identity:  guest.Identity{RunID: "kvm", AttemptID: id, OperationID: fieldCpu, BootID: boot},
			Deadline:  time.Now().Add(20 * time.Second),
			Operation: "cpu-burn",
			CPU: &guest.CPUManifest{
				BinarySHA256: digest,
				Workers:      []guest.CPUWorker{{Threads: 1, DurationMillis: duration}, {Threads: 1, DurationMillis: duration}},
				Expires:      time.Now().Add(expiry),
			},
		}
	}
}

func runIdentityCheck(boot string) {
	identity := guest.Request{
		Version:   guest.Version,
		Method:    guest.Inspect,
		Identity:  guest.Identity{RunID: "kvm", AttemptID: identityLabel, OperationID: identityLabel, BootID: boot},
		Deadline:  time.Now().Add(10 * time.Second),
		Operation: identityLabel,
	}
	state(identity, guest.Inspect, "ready")
	wrong := identity

	wrong.Identity.BootID = "wrong"
	if _, e := call(wrong); e == nil {
		fail("wrong boot accepted")
	}

	fmt.Println("KVM-PASS identity")
}

func runLifecycleCheck(newReq func(string, int64, time.Duration) guest.Request) {
	r := newReq("complete", 100, 8*time.Second)
	state(r, guest.Prepare, "prepared")
	state(r, guest.Start, "started")
	r.Method = guest.Start

	r.CPU = nil
	if _, e := call(r); e == nil {
		fail("duplicate start accepted")
	}

	waitFor(filepath.Join(attemptDir(r.Identity), "complete"), 6*time.Second)
	r.Method = guest.Collect

	out, e := call(r)
	if e != nil || out.State != "complete" || len(out.Evidence) != 2 {
		fail("collect state=%q evidence=%d err=%v", out.State, len(out.Evidence), e)
	}

	state(r, guest.Stop, "stopped")
	state(r, guest.Restore, "restored")
	fmt.Println("KVM-PASS lifecycle")
}

func runInterruptCheck(newReq func(string, int64, time.Duration) guest.Request) {
	r := newReq("interrupt", 5000, 8*time.Second)
	state(r, guest.Prepare, "prepared")
	state(r, guest.Start, "started")
	dir := attemptDir(r.Identity)
	waitFor(filepath.Join(dir, "start"), 4*time.Second)

	var monitor guest.ProcessIdentity

	data, e := os.ReadFile(filepath.Join(dir, "monitor.json"))
	must(e)
	must(json.Unmarshal(data, &monitor))
	must(guest.Fence(monitor))
	state(r, guest.Restore, "restored")

	gone, e := guest.WorkersGone(dir)
	if e != nil || !gone {
		fail("interrupted workers remain: %v", e)
	}

	r.Method = guest.Collect

	r.CPU = nil
	if _, e = call(r); e == nil {
		fail("interrupted result accepted")
	}

	fmt.Println("KVM-PASS interruption")
}

func runWatchdogCheck(newReq func(string, int64, time.Duration) guest.Request) {
	r := newReq("watchdog", 5000, 2*time.Second)
	state(r, guest.Prepare, "prepared")
	r.Method = guest.Start
	r.CPU = nil
	loseStartReply(r)

	dir := attemptDir(r.Identity)
	waitFor(filepath.Join(dir, "monitor.json"), time.Second)
	waitFor(filepath.Join(dir, "start"), time.Second)

	if _, err := call(r); err == nil {
		fail("start replay accepted after reply stream disconnected")
	}

	time.Sleep(2500 * time.Millisecond)

	gone, e := guest.WorkersGone(dir)
	if e != nil || !gone {
		fail("watchdog workers remain: %v", e)
	}

	r.Method = guest.Collect

	r.CPU = nil
	if _, e = call(r); e == nil {
		fail("expired result accepted")
	}

	state(r, guest.Restore, "restored")
	fmt.Println("KVM-PASS watchdog")
	fmt.Println("KVM-PASS lost-start-reply")
}

func loseStartReply(r guest.Request) {
	data, err := json.Marshal(r)
	must(err)

	reader, writer, err := os.Pipe()
	must(err)
	must(reader.Close())

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "/k8labs-guest")
	cmd.Stdin = bytes.NewReader(data)
	cmd.Stdout = writer
	err = cmd.Run()

	must(writer.Close())

	if _, failed := errors.AsType[*exec.ExitError](err); !failed || ctx.Err() != nil {
		fail("guest helper did not lose its reply stream: %v", err)
	}
}

func runOptionalSmoke(boot string) {
	cmdline, err := os.ReadFile("/proc/cmdline")
	must(err)

	for _, field := range strings.Fields(string(cmdline)) {
		if field == "k8labs.modes=smoke-v1" {
			must(modesSmoke(boot))
			fmt.Println("KVM-PASS modes-smoke-20")
		}
	}
}

func shutdownGuest() {
	fmt.Println("KVM-PASS all")
	must(unix.Reboot(unix.LINUX_REBOOT_CMD_POWER_OFF))

	for {
		time.Sleep(time.Second)
	}
}

func main() {
	if err := guardGuest(); err != nil {
		fmt.Fprintln(os.Stderr, "refusing non-disposable guest:", err)
		os.Exit(2)
	}

	if isChildMode() {
		runChild()
		return
	}

	boot, digest := setupGuest()
	newReq := newGuestRequest(boot, digest)
	runIdentityCheck(boot)
	runLifecycleCheck(newReq)
	runInterruptCheck(newReq)
	runWatchdogCheck(newReq)
	cgroupCheck(newReq)
	schedulerCheck()
	s04Check(boot)
	ginkgoCheck(boot)
	s05Check(boot)
	must(fiveModes())
	fmt.Println("KVM-PASS five-modes")
	runOptionalSmoke(boot)
	shutdownGuest()
}
