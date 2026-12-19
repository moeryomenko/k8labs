//go:build linux

package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/moeryomenko/k8labs/internal/execx"
	"github.com/moeryomenko/k8labs/internal/guest"
)

func fail(format string, args ...any) { fmt.Fprintf(os.Stderr, format+"\n", args...); os.Exit(1) }
func requireNamespace() error {
	if os.Getenv("K8LABS_KVM_SSH_TEST") != "1" {
		return fmt.Errorf("missing explicit opt-in")
	}

	parent := os.Getenv("K8LABS_PARENT_NETNS")

	current, e := os.Readlink("/proc/self/ns/net")
	if e != nil || parent == "" || current == parent {
		return fmt.Errorf("not in isolated network namespace")
	}

	links, e := net.Interfaces()
	if e != nil || len(links) != 1 || links[0].Name != "lo" {
		return fmt.Errorf("network namespace is not loopback-only")
	}

	return nil
}

func parseKVMSSHArgs() (dir string, pid int) {
	if err := requireNamespace(); err != nil {
		fail("refusing SSH test: %v", err)
	}

	if len(os.Args) != 3 || !filepath.IsAbs(os.Args[1]) {
		fail("expected private directory")
	}

	dir = os.Args[1]

	pid, err := strconv.Atoi(os.Args[2])
	if err != nil || pid <= 1 {
		fail("invalid QEMU PID")
	}

	return dir, pid
}

func openKVMSSHRoot(dir string) *os.Root {
	root, err := os.OpenRoot(dir)
	if err != nil {
		fail("open private directory: %v", err)
	}

	return root
}

func waitKVMSSHBoot(root *os.Root, pid int) string {
	pattern := regexp.MustCompile(`(?m)^KVMSSH_BOOT ([0-9a-f-]{36})\r?$`)

	var boot string

	end := time.Now().Add(180 * time.Second)
	for time.Now().Before(end) {
		if syscall.Kill(pid, 0) != nil {
			fail("QEMU exited before guest readiness")
		}

		b, _ := root.ReadFile("serial.log")
		if m := pattern.FindSubmatch(b); m != nil {
			boot = string(m[1])
			break
		}

		time.Sleep(250 * time.Millisecond)
	}

	if boot == "" {
		fail("guest readiness/boot identity timed out")
	}

	return boot
}

func kvmSSHTransport(dir string) guest.SSH {
	return guest.SSH{
		Binary:     "/usr/bin/ssh",
		KnownHosts: filepath.Join(dir, "known_hosts"),
		PrivateKey: filepath.Join(dir, "client"),
		Target:     "root@127.0.0.1",
		Run:        execx.Run,
	}
}

func callGuestSSH(transport guest.SSH, r guest.Request) (guest.Response, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	return transport.Call(ctx, r)
}

func checkKVMSSHIdentity(s guest.SSH, dir, boot string) {
	request := guest.Request{
		Version:   guest.Version,
		Method:    guest.Inspect,
		Identity:  guest.Identity{RunID: "kvmssh", AttemptID: identityLabel, OperationID: identityLabel, BootID: boot},
		Deadline:  time.Now().Add(90 * time.Second),
		Operation: identityLabel,
	}

	resp, err := callGuestSSH(s, request)
	if err != nil || resp.State != "ready" {
		fail("identity: %+v %v", resp, err)
	}

	var sshError string

	bad := s
	bad.KnownHosts = filepath.Join(dir, "wrong_known_hosts")

	bad.Run = func(ctx context.Context, r execx.Request) (execx.Result, error) {
		res, e := execx.Run(ctx, r)
		sshError = string(res.Stderr)

		return res, e
	}
	if _, err = callGuestSSH(bad, request); err == nil ||
		(!strings.Contains(sshError, "Host key verification failed") && !strings.Contains(sshError, "REMOTE HOST IDENTIFICATION HAS CHANGED")) {
		fail("wrong host key not rejected by SSH: %v %s", err, sshError)
	}

	wrong := request

	wrong.Identity.BootID = "wrong"
	if _, err = callGuestSSH(s, wrong); err == nil {
		fail("wrong guest boot accepted")
	}

	fmt.Printf("KVMSSH-PASS identity boot=%s host-key-rejection\n", boot)
}

func lifecycleRequest(root *os.Root, boot string) guest.Request {
	digestData, err := root.ReadFile("digest")
	if err != nil {
		fail("digest: %v", err)
	}

	digest := strings.TrimSpace(string(digestData))

	return guest.Request{
		Version:   guest.Version,
		Method:    guest.Prepare,
		Identity:  guest.Identity{RunID: "kvmssh", AttemptID: "attempt", OperationID: "cpu", BootID: boot},
		Deadline:  time.Now().Add(60 * time.Second),
		Operation: "cpu-burn",
		CPU: &guest.CPUManifest{
			BinarySHA256: digest,
			Workers:      []guest.CPUWorker{{Threads: 1, DurationMillis: 100}, {Threads: 1, DurationMillis: 100}},
			Expires:      time.Now().Add(30 * time.Second),
		},
	}
}

func waitForLifecycleCompletion(s guest.SSH, r guest.Request) guest.Response {
	var (
		resp guest.Response
		err  error
	)

	limit := time.Now().Add(15 * time.Second)
	for time.Now().Before(limit) {
		resp, err = callGuestSSH(s, r)
		if err != nil {
			fail("inspect: %v", err)
		}

		if resp.State == "complete" {
			break
		}

		time.Sleep(200 * time.Millisecond)
	}

	return resp
}

func stopAndRestore(s guest.SSH, r guest.Request) {
	for _, method := range []guest.Method{guest.Stop, guest.Restore} {
		r.Method = method
		if _, err := callGuestSSH(s, r); err != nil {
			fail("%s: %v", method, err)
		}
	}
}

func checkKVMSSHLifecycle(s guest.SSH, root *os.Root, boot string) {
	r := lifecycleRequest(root, boot)

	resp, err := callGuestSSH(s, r)
	if err != nil || resp.State != "prepared" {
		fail("prepare: %+v %v", resp, err)
	}

	r.Method = guest.Start
	r.CPU = nil

	resp, err = callGuestSSH(s, r)
	if err != nil || resp.State != "started" {
		fail("start: %+v %v", resp, err)
	}

	if _, err = callGuestSSH(s, r); err == nil {
		fail("duplicate start accepted")
	}

	r.Method = guest.Inspect

	resp = waitForLifecycleCompletion(s, r)
	if resp.State != "complete" {
		fail("completion timeout")
	}

	r.Method = guest.Collect

	resp, err = callGuestSSH(s, r)
	if err != nil || len(resp.Evidence) != 2 {
		fail("collect: %+v %v", resp, err)
	}

	stopAndRestore(s, r)
	fmt.Println("KVMSSH-PASS lifecycle")
}

func main() {
	dir, pid := parseKVMSSHArgs()

	root := openKVMSSHRoot(dir)
	defer func() { _ = root.Close() }()

	boot := waitKVMSSHBoot(root, pid)
	s := kvmSSHTransport(dir)
	checkKVMSSHIdentity(s, dir, boot)
	checkKVMSSHLifecycle(s, root, boot)
}
