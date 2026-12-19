//go:build linux

package ginkgo_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	"github.com/onsi/ginkgo/v2/types"
	. "github.com/onsi/gomega"

	"github.com/moeryomenko/k8labs/internal/guest"
	"github.com/moeryomenko/k8labs/internal/ownership"
)

func guard() error {
	if os.Getppid() != 1 {
		return fmt.Errorf("not child of guest PID 1")
	}

	parent, e := os.Readlink("/proc/1/exe")
	if e != nil || parent != "/init" {
		return fmt.Errorf("unexpected PID 1")
	}

	exe, e := os.Readlink("/proc/self/exe")
	if e != nil || exe != "/ginkgo-test" {
		return fmt.Errorf("unexpected executable")
	}

	marker, e := os.ReadFile("/k8labs-kvm-disposable-v1")
	if e != nil || string(marker) != "k8labs-guest-test-v1\n" {
		return fmt.Errorf("missing initramfs marker")
	}

	cmdline, e := os.ReadFile("/proc/cmdline")
	if e != nil || !strings.Contains(" "+strings.TrimSpace(string(cmdline))+" ", " k8labs.disposable=guest-v1 ") {
		return fmt.Errorf("missing kernel marker")
	}

	return nil
}

func TestTimeoutSuite(t *testing.T) {
	if os.Getenv("K8LABS_GINKGO_GUEST") != "1" {
		t.Skip("explicit guest-only test")
	}

	if err := guard(); err != nil {
		t.Fatalf("refusing host: %v", err)
	}

	RegisterFailHandler(Fail)
	RunSpecs(t, "guest timeout qualification")
}

func TestHostRefusal(t *testing.T) {
	if os.Getenv("K8LABS_GINKGO_GUEST") != "1" {
		if err := guard(); err == nil {
			t.Fatal("guard accepted host")
		}
	}
}

var _ = ReportAfterSuite("classify", func(report Report) {
	if report.SpecReports.CountWithState(types.SpecStateTimedout) == 1 &&
		report.SpecReports.CountWithState(
			types.SpecStateFailed|types.SpecStatePanicked|types.SpecStateInterrupted|types.SpecStateAborted,
		) == 0 {
		fmt.Println("GINKGO-EXPECTED-TIMEOUT")
	}
})

var _ = Describe("owned guest workload", func() {
	It("cleans up after its actual spec timeout", func(ctx SpecContext) {
		const (
			runID = "g04-timeout-run-01"
			group = "/sys/fs/cgroup/k8labs-ginkgo-owned"
		)

		var (
			cmd     *exec.Cmd
			id      guest.ProcessIdentity
			release func()
			created bool
			boot    string
		)

		DeferCleanup(func() {
			cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			Expect(cleanup.Err()).NotTo(HaveOccurred())

			current, e := os.ReadFile("/proc/sys/kernel/random/boot_id")
			Expect(e).NotTo(HaveOccurred())
			Expect(strings.TrimSpace(string(current))).To(Equal(boot))

			binding, e := os.ReadFile("/state/ginkgo-run-binding")
			Expect(e).NotTo(HaveOccurred())
			Expect(string(binding)).To(Equal(runID + "\n" + boot + "\n"))

			if cmd != nil && cmd.Process != nil {
				Expect(guest.Fence(id)).To(Succeed())

				done := make(chan error, 1)
				go func() { done <- cmd.Wait() }()

				select {
				case err := <-done:
					var exitErr *exec.ExitError
					Expect(err == nil || errors.As(err, &exitErr)).To(BeTrue())
				case <-cleanup.Done():
					Fail("worker did not exit")
				}
			}

			if created {
				procs, e := os.ReadFile(group + "/cgroup.procs")
				Expect(e).NotTo(HaveOccurred())
				Expect(strings.TrimSpace(string(procs))).To(BeEmpty())
				Expect(os.Remove(group)).To(Succeed())
			}

			Expect(os.Remove("/state/ginkgo-run-binding")).To(Succeed())
			fmt.Printf("GINKGO-CLEANUP-VERIFIED run=%s key=restore/%s boot=%s\n", runID, runID, boot)

			if release != nil {
				release()
			}

			fmt.Println("GINKGO-LEASE-RELEASED")
		})

		b, e := os.ReadFile("/proc/sys/kernel/random/boot_id")
		Expect(e).NotTo(HaveOccurred())

		boot = strings.TrimSpace(string(b))
		Expect(boot).NotTo(BeEmpty())
		Expect(os.WriteFile("/state/ginkgo-run-binding", []byte(runID+"\n"+boot+"\n"), 0o600)).To(Succeed())
		release, e = ownership.Acquire(ctx, "/state", []ownership.Scope{{Level: ownership.Run, Name: runID + "/" + boot}})
		Expect(e).NotTo(HaveOccurred())
		Expect(os.Mkdir(group, 0o755)).To(Succeed())

		created = true
		fd, e := syscall.Open(group, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
		Expect(e).NotTo(HaveOccurred())

		defer func() { _ = syscall.Close(fd) }()

		cmd = exec.Command(
			"/cpu_burn",
			"--threads",
			"1",
			"--duration",
			"30",
			"--wait-file",
			"/state/ginkgo-barrier",
			"--output",
			"/state/ginkgo-output.json",
		)
		cmd.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: fd}
		Expect(cmd.Start()).To(Succeed())
		id, e = guest.ObserveProcess(cmd.Process.Pid)
		Expect(e).NotTo(HaveOccurred())
		Expect(os.WriteFile("/state/ginkgo-barrier", []byte("start"), 0o600)).To(Succeed())

		procs, e := os.ReadFile(group + "/cgroup.procs")
		Expect(e).NotTo(HaveOccurred())
		Expect(strings.TrimSpace(string(procs))).NotTo(BeEmpty())
		fmt.Println("GINKGO-WORKER-ACTIVE")
		<-ctx.Done()
	}, SpecTimeout(2*time.Second), GracePeriod(3*time.Second))
})
