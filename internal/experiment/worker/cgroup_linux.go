//go:build linux

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/moeryomenko/k8labs/internal/guest"
	"github.com/moeryomenko/k8labs/internal/guest/tuning"
)

// CgroupAttacher writes only into an explicitly owned group. The caller must
// hold an external writer fence covering Root for the entire worker lifetime.
type CgroupAttacher struct {
	Root    string
	Session tuning.Session
	// VerifyScope must freshly bind the root and group path to this owner.
	VerifyScope func(context.Context, string, string) error
	Parents     map[string]string
}

func (a CgroupAttacher) openGroup(ctx context.Context, group string) (parentFD, groupFD int, resultErr error) {
	if err := ctx.Err(); err != nil {
		return -1, -1, err
	}

	if !token.MatchString(group) || a.VerifyScope == nil || !filepath.IsAbs(a.Root) || filepath.Clean(a.Root) != a.Root {
		return -1, -1, errors.New("invalid cgroup scope")
	}

	resolved, err := filepath.EvalSymlinks(a.Root)
	if err != nil || resolved != a.Root {
		return -1, -1, errors.New("noncanonical cgroup root")
	}

	root, err := unix.Open(a.Root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return -1, -1, err
	}

	return openGroupAncestry(a, ctx, group, root)
}

func openGroupAncestry(
	a CgroupAttacher,
	ctx context.Context,
	group string,
	root int,
) (parentFD, groupFD int, openErr error) {
	chain := []string{}

	seen := map[string]bool{group: true}
	for p := a.Parents[group]; p != ""; p = a.Parents[p] {
		if !token.MatchString(p) || seen[p] || len(chain) >= 32 {
			_ = unix.Close(root)
			return -1, -1, errors.New("invalid cgroup ancestry")
		}

		seen[p] = true
		chain = append(chain, p)
	}

	for i := len(chain) - 1; i >= 0; i-- {
		if err := a.VerifyScope(ctx, a.Root, chain[i]); err != nil {
			_ = unix.Close(root)
			return -1, -1, err
		}

		next, e := unix.Openat(root, chain[i], unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
		_ = unix.Close(root)

		if e != nil {
			return -1, -1, e
		}

		root = next
	}

	dir, err := unix.Openat(root, group, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		_ = unix.Close(root)
		return -1, -1, err
	}

	return root, dir, nil
}

func (a CgroupAttacher) check(ctx context.Context, group string) error {
	if invalidAttacherSession(a) {
		return errors.New("missing cgroup identity")
	}

	if a.VerifyScope == nil {
		return errors.New("missing cgroup scope verifier")
	}

	if err := a.VerifyScope(ctx, a.Root, group); err != nil {
		return err
	}

	if err := a.Session.Owner.Validate(); err != nil {
		return err
	}

	v, err := a.Session.Env.Inspect(ctx, tuning.Resource{Kind: tuning.Cgroup, Name: group})
	if err != nil {
		return err
	}

	if err := a.Session.Owner.Match(v.Owner); err != nil {
		return err
	}

	if v.BootID != a.Session.BootID {
		return errors.New("cgroup boot changed")
	}

	var state string
	if json.Unmarshal(v.Value, &state) != nil || state != statusPresent {
		return errors.New("owned cgroup is not present")
	}

	return nil
}

func invalidAttacherSession(a CgroupAttacher) bool {
	return nilValue(a.Session.Env) || !token.MatchString(a.Session.BootID)
}

// Attach verifies the process boot and start identity before and after the
// cgroup.procs write and verifies fresh membership. The caller must keep the
// child unreaped throughout attachment and retain its worker fence until all
// processes have exited.
func (a CgroupAttacher) Attach(ctx context.Context, group string, pid int) error {
	if err := validateAttachRequest(ctx, a, group); err != nil {
		return err
	}

	id, err := observeBootProcess(pid, a.Session.BootID)
	if err != nil {
		return err
	}

	root, dir, err := a.openGroup(ctx, group)
	if err != nil {
		return err
	}

	defer func() { _ = unix.Close(root) }()
	defer func() { _ = unix.Close(dir) }()

	if err := verifyCgroupDirectory(root, dir, group); err != nil {
		return err
	}

	if err := writeProcessMembership(dir, pid); err != nil {
		return err
	}

	return verifyAttachmentState(ctx, a, group, dir, pid, id)
}

func validateAttachRequest(ctx context.Context, a CgroupAttacher, group string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	if !token.MatchString(group) || !filepath.IsAbs(a.Root) || filepath.Clean(a.Root) != a.Root {
		return errors.New("invalid cgroup scope")
	}

	resolved, err := filepath.EvalSymlinks(a.Root)
	if err != nil || resolved != a.Root {
		return errors.New("noncanonical cgroup root")
	}

	if err := a.check(ctx, group); err != nil {
		return err
	}

	return nil
}

func observeBootProcess(pid int, bootID string) (guest.ProcessIdentity, error) {
	id, err := guest.ObserveProcess(pid)
	if err != nil {
		return guest.ProcessIdentity{}, err
	}

	if id.BootID != bootID {
		return guest.ProcessIdentity{}, errors.New("process boot changed")
	}

	return id, nil
}

func verifyCgroupDirectory(root, dir int, group string) error {
	var opened, current unix.Stat_t
	if err := unix.Fstat(dir, &opened); err != nil {
		return err
	}

	if err := unix.Fstatat(root, group, &current, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}

	if opened.Dev != current.Dev || opened.Ino != current.Ino || current.Mode&unix.S_IFMT != unix.S_IFDIR {
		return errors.New("cgroup directory changed")
	}

	return nil
}

func writeProcessMembership(dir, pid int) error {
	fd, err := unix.Openat(dir, "cgroup.procs", unix.O_WRONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}

	f := os.NewFile(uintptr(fd), "cgroup.procs")

	_, err = fmt.Fprintf(f, "%d\n", pid)
	if e := f.Close(); err == nil {
		err = e
	}

	return err
}

func verifyAttachmentState(
	ctx context.Context,
	a CgroupAttacher,
	group string,
	dir, pid int,
	id guest.ProcessIdentity,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	again, err := guest.ObserveProcess(pid)
	if err != nil || again != id {
		return errors.New("process identity changed during attachment")
	}

	if err := a.check(ctx, group); err != nil {
		return err
	}

	return verifyProcessMembership(dir, pid)
}

func verifyProcessMembership(dir, pid int) error {
	fd, err := unix.Openat(dir, "cgroup.procs", unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}

	f := os.NewFile(uintptr(fd), "cgroup.procs")

	raw, err := io.ReadAll(io.LimitReader(f, 1<<20+1))
	if e := f.Close(); err == nil {
		err = e
	}

	if err != nil {
		return err
	}

	if len(raw) > 1<<20 {
		return errors.New("cgroup membership too large")
	}

	want := strconv.Itoa(pid)
	for _, entry := range strings.Fields(string(raw)) {
		if entry == want {
			return nil
		}
	}

	return errors.New("cgroup membership not verified")
}

// ReadCounters obtains a fresh owned cpu.stat observation under the same
// external fence as attachment. It does not interpret counter resets.
func (a CgroupAttacher) ReadCounters(ctx context.Context, group string) (tuning.CPUStat, error) {
	if err := validateCounterTarget(a, ctx, group); err != nil {
		return nil, err
	}

	resolved, err := filepath.EvalSymlinks(a.Root)
	if err != nil || resolved != a.Root {
		return nil, errors.New("noncanonical cgroup root")
	}

	if err := a.check(ctx, group); err != nil {
		return nil, err
	}

	root, dir, err := a.openGroup(ctx, group)
	if err != nil {
		return nil, err
	}

	defer func() { _ = unix.Close(root) }()
	defer func() { _ = unix.Close(dir) }()

	var opened, current unix.Stat_t
	if err := unix.Fstat(dir, &opened); err != nil {
		return nil, err
	}

	if err := unix.Fstatat(root, group, &current, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return nil, err
	}

	if err := validateCounterDirectory(&opened, &current); err != nil {
		return nil, err
	}

	fd, err := unix.Openat(dir, "cpu.stat", unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}

	return readCounterFile(a, ctx, group, fd)
}

func validateCounterDirectory(opened, current *unix.Stat_t) error {
	if opened.Dev != current.Dev || opened.Ino != current.Ino || current.Mode&unix.S_IFMT != unix.S_IFDIR {
		return errors.New("cgroup directory changed")
	}

	return nil
}

func validateCounterTarget(a CgroupAttacher, ctx context.Context, group string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	if !token.MatchString(group) || !filepath.IsAbs(a.Root) || filepath.Clean(a.Root) != a.Root {
		return errors.New("invalid cgroup scope")
	}

	return nil
}

func readCounterFile(a CgroupAttacher, ctx context.Context, group string, fd int) (tuning.CPUStat, error) {
	f := os.NewFile(uintptr(fd), "cpu.stat")

	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = errors.New("invalid cpu.stat")
	}

	var counters tuning.CPUStat
	if err == nil {
		counters, err = tuning.ReadCPUStat(f)
	}

	if e := f.Close(); err == nil {
		err = e
	}

	if err != nil {
		return nil, err
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	if err := a.check(ctx, group); err != nil {
		return nil, err
	}

	return counters, nil
}

// ReadConfig verifies the current owned controller values for a measured group.
func (a CgroupAttacher) ReadConfig(ctx context.Context, group string) (tuning.GroupConfig, error) {
	var zero tuning.GroupConfig
	if err := a.check(ctx, group); err != nil {
		return zero, err
	}

	return readVerifiedCgroupConfig(a, ctx, group)
}

func readVerifiedCgroupConfig(a CgroupAttacher, ctx context.Context, group string) (tuning.GroupConfig, error) {
	var zero tuning.GroupConfig

	root, dir, err := a.openGroup(ctx, group)
	if err != nil {
		return zero, err
	}

	defer func() { _ = unix.Close(root) }()
	defer func() { _ = unix.Close(dir) }()

	opened, err := cgroupDirStats(dir)
	if err != nil {
		return zero, err
	}

	if err := verifyCgroupAt(root, group, opened, "cgroup changed before readback"); err != nil {
		return zero, err
	}

	value, err := configAt(dir)
	if err != nil {
		return zero, err
	}

	if err := a.check(ctx, group); err != nil {
		return zero, err
	}

	if err := verifyCgroupAt(root, group, opened, "cgroup changed during readback"); err != nil {
		return zero, err
	}

	return value, nil
}

func cgroupDirStats(dir int) (unix.Stat_t, error) {
	var opened unix.Stat_t
	if err := unix.Fstat(dir, &opened); err != nil {
		return unix.Stat_t{}, err
	}

	return opened, nil
}

func verifyCgroupAt(root int, group string, opened unix.Stat_t, message string) error {
	var current unix.Stat_t
	if err := unix.Fstatat(root, group, &current, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}

	if opened.Dev != current.Dev || opened.Ino != current.Ino {
		return errors.New(message)
	}

	return nil
}

// GroupEmpty verifies cgroup.events reports no processes in the group or its descendants.
func (a CgroupAttacher) GroupEmpty(ctx context.Context, group string) (bool, error) {
	if err := a.check(ctx, group); err != nil {
		return false, err
	}

	root, dir, err := a.openGroup(ctx, group)
	if err != nil {
		return false, err
	}

	defer func() { _ = unix.Close(root) }()
	defer func() { _ = unix.Close(dir) }()

	text, err := readController(dir, "cgroup.events")
	if err != nil {
		return false, err
	}

	populated, populatedErr := parsePopulatedEvent(text)
	if populatedErr != nil {
		return false, populatedErr
	}

	if err := a.check(ctx, group); err != nil {
		return false, err
	}

	var opened, current unix.Stat_t
	if err := unix.Fstat(dir, &opened); err != nil {
		return false, err
	}

	if err := unix.Fstatat(root, group, &current, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return false, err
	}

	if opened.Dev != current.Dev || opened.Ino != current.Ino {
		return false, errors.New("cgroup changed during empty check")
	}

	return !populated, nil
}

func parsePopulatedEvent(text string) (bool, error) {
	found := false
	populated := false

	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) > 0 && fields[0] == "populated" {
			if found || len(fields) != 2 || (fields[1] != "0" && fields[1] != "1") {
				return false, errors.New("invalid populated event")
			}

			found = true
			populated = fields[1] == "1"
		}
	}

	if !found {
		return false, errors.New("missing populated event")
	}

	return populated, nil
}

// FenceGroup kills the entire owned subtree, then waits for a verified empty observation.
func (a CgroupAttacher) FenceGroup(ctx context.Context, group string) error {
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("group fence requires deadline")
	}

	if err := a.check(ctx, group); err != nil {
		return err
	}

	root, dir, err := a.openGroup(ctx, group)
	if err != nil {
		return err
	}

	defer func() { _ = unix.Close(root) }()
	defer func() { _ = unix.Close(dir) }()

	var opened, current unix.Stat_t
	if err := unix.Fstat(dir, &opened); err != nil {
		return err
	}

	if err := unix.Fstatat(root, group, &current, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}

	if opened.Dev != current.Dev || opened.Ino != current.Ino {
		return errors.New("cgroup changed before fence")
	}

	if err := a.check(ctx, group); err != nil {
		return err
	}

	if err := writeController(dir, "cgroup.kill", "1"); err != nil {
		return err
	}

	return waitForEmptyGroup(a, ctx, group)
}

func waitForEmptyGroup(a CgroupAttacher, ctx context.Context, group string) error {
	for {
		empty, err := a.GroupEmpty(ctx, group)
		if err != nil {
			return err
		}

		if empty {
			return nil
		}

		timer := time.NewTimer(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
