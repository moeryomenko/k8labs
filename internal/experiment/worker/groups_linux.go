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

	"golang.org/x/sys/unix"

	"github.com/moeryomenko/k8labs/internal/guest/tuning"
	"github.com/moeryomenko/k8labs/internal/ownership"
)

// GroupFS operates only inside a fenced and ownership-verified delegated root.
type GroupFS interface {
	Present(context.Context, string) (bool, error)
	Create(context.Context, string) error
	Remove(context.Context, string) error
}

// GroupConfigFS reads and changes CPU controller settings within the same
// fenced group scope. Write must reject a changed before-image and verify the
// resulting values. Implementations must not adopt pre-existing groups.
type GroupConfigFS interface {
	ReadConfig(context.Context, string) (tuning.GroupConfig, error)
	WriteConfig(context.Context, string, tuning.GroupConfig, tuning.GroupConfig, string) error
}

// GroupEnvironment adds flat cgroup operations to a mode environment. Its
// allowlist and fresh identity reader must be bound to the held writer fence.
type GroupEnvironment struct {
	Base     tuning.Environment
	FS       GroupFS
	ConfigFS GroupConfigFS
	Allowed  map[string]bool
	Identity func(context.Context) (ownership.Identity, string, error)
}

func (g GroupEnvironment) Inspect(ctx context.Context, r tuning.Resource) (tuning.Observed, error) {
	if err := ctx.Err(); err != nil {
		return tuning.Observed{}, err
	}

	if r.Kind != tuning.Cgroup && r.Kind != tuning.CgroupConfig {
		return g.inspectBase(ctx, r)
	}

	if err := validateGroupTarget(g, r); err != nil {
		return tuning.Observed{}, err
	}

	owner, boot, err := g.Identity(ctx)
	if err != nil {
		return tuning.Observed{}, err
	}

	present, err := g.FS.Present(ctx, r.Name)
	if err != nil {
		return tuning.Observed{}, err
	}

	return inspectGroupConfiguration(g, ctx, r, owner, boot, present)
}

func (g GroupEnvironment) inspectBase(ctx context.Context, r tuning.Resource) (tuning.Observed, error) {
	if nilValue(g.Base) {
		return tuning.Observed{}, errors.New("missing base environment")
	}

	return g.Base.Inspect(ctx, r)
}

func validateGroupTarget(g GroupEnvironment, r tuning.Resource) error {
	if !token.MatchString(r.Name) || !g.Allowed[r.Name] || nilValue(g.FS) || g.Identity == nil {
		return errors.New("unowned group")
	}

	return nil
}

func inspectGroupConfiguration(
	g GroupEnvironment,
	ctx context.Context,
	r tuning.Resource,
	owner ownership.Identity,
	boot string,
	present bool,
) (tuning.Observed, error) {
	if r.Kind == tuning.CgroupConfig {
		if !present || nilValue(g.ConfigFS) {
			return tuning.Observed{}, errors.New("group configuration unavailable")
		}

		config, e := g.ConfigFS.ReadConfig(ctx, r.Name)
		if e != nil {
			return tuning.Observed{}, e
		}

		again, bootAgain, e := g.Identity(ctx)
		if e != nil {
			return tuning.Observed{}, e
		}

		if e = owner.Match(again); e != nil || bootAgain != boot {
			return tuning.Observed{}, errors.New("group identity changed during read")
		}

		value, e := json.Marshal(config)
		if e != nil {
			return tuning.Observed{}, e
		}

		return tuning.Observed{Owner: owner, BootID: boot, Value: value}, nil
	}

	state := statusAbsent
	if present {
		state = statusPresent
	}

	value, _ := json.Marshal(state)

	return tuning.Observed{Owner: owner, BootID: boot, Value: value}, nil
}

func (g GroupEnvironment) Write(ctx context.Context, r tuning.Resource, old, next json.RawMessage, key string) error {
	if r.Kind != tuning.Cgroup && r.Kind != tuning.CgroupConfig {
		return g.writeBase(ctx, r, old, next, key)
	}

	if key == "" {
		return errors.New("missing operation key")
	}

	observed, err := g.Inspect(ctx, r)
	if err != nil {
		return err
	}

	if r.Kind == tuning.CgroupConfig {
		return g.writeGroupConfig(ctx, r, old, next, key, observed.Value)
	}

	return g.writeGroupState(ctx, r, old, next, observed.Value)
}

func (g GroupEnvironment) writeBase(
	ctx context.Context,
	r tuning.Resource,
	old, next json.RawMessage,
	key string,
) error {
	if nilValue(g.Base) {
		return errors.New("missing base environment")
	}

	return g.Base.Write(ctx, r, old, next, key)
}

func (g GroupEnvironment) writeGroupConfig(
	ctx context.Context,
	r tuning.Resource,
	old, next json.RawMessage,
	key string,
	observed json.RawMessage,
) error {
	var before, after, current tuning.GroupConfig
	if json.Unmarshal(old, &before) != nil || json.Unmarshal(next, &after) != nil ||
		json.Unmarshal(observed, &current) != nil || current != before {
		return errors.New("group configuration precondition changed")
	}

	if err := g.ConfigFS.WriteConfig(ctx, r.Name, before, after, key); err != nil {
		return err
	}

	updated, err := g.Inspect(ctx, r)
	if err != nil {
		return err
	}

	if json.Unmarshal(updated.Value, &current) != nil || current != after {
		return errors.New("group configuration postcondition failed")
	}

	return nil
}

func (g GroupEnvironment) writeGroupState(
	ctx context.Context,
	r tuning.Resource,
	old, next json.RawMessage,
	observed json.RawMessage,
) error {
	var before, after, current string
	if json.Unmarshal(old, &before) != nil || json.Unmarshal(next, &after) != nil ||
		json.Unmarshal(observed, &current) != nil || current != before {
		return errors.New("group precondition changed")
	}

	if err := g.applyGroupTransition(ctx, r.Name, before, after); err != nil {
		return err
	}

	updated, err := g.Inspect(ctx, r)
	if err != nil {
		return err
	}

	if json.Unmarshal(updated.Value, &current) != nil || current != after {
		return errors.New("group postcondition failed")
	}

	return nil
}

func (g GroupEnvironment) applyGroupTransition(ctx context.Context, name, before, after string) error {
	switch {
	case before == statusAbsent && after == statusPresent:
		return g.FS.Create(ctx, name)
	case before == statusPresent && after == statusAbsent:
		return g.FS.Remove(ctx, name)
	default:
		return errors.New("unsupported group transition")
	}
}

func (g GroupEnvironment) Fence(ctx context.Context) error {
	if nilValue(g.Base) {
		return errors.New("missing base environment")
	}

	return g.Base.Fence(ctx)
}

// LinuxGroupFS accesses cgroup v2 only. Verify must bind the exact root and
// group to the caller's current ownership proof on each operation; the caller
// must hold an external writer fence until all processes and cleanup finish.
type LinuxGroupFS struct {
	Root   string
	Verify func(context.Context, string, string) error
	// Parents maps logical group IDs to logical parent IDs; absent means root.
	Parents map[string]string
}

var errParentAbsent = errors.New("parent cgroup absent")

func (g LinuxGroupFS) open(ctx context.Context, name string) (int, error) {
	if err := validateGroupOpen(ctx, g, name); err != nil {
		return -1, err
	}

	fd, err := unix.Open(g.Root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return -1, err
	}

	var stat unix.Statfs_t
	if err = unix.Fstatfs(fd, &stat); err != nil || stat.Type != unix.CGROUP2_SUPER_MAGIC {
		_ = unix.Close(fd)
		return -1, errors.New("root is not cgroup v2")
	}

	return openGroupAncestors(g, ctx, name, fd)
}

func validateGroupOpen(ctx context.Context, g LinuxGroupFS, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	if !token.MatchString(name) || g.Verify == nil || !filepath.IsAbs(g.Root) || filepath.Clean(g.Root) != g.Root {
		return errors.New("invalid cgroup scope")
	}

	resolved, err := filepath.EvalSymlinks(g.Root)
	if err != nil || resolved != g.Root {
		return errors.New("noncanonical cgroup root")
	}

	return g.Verify(ctx, g.Root, name)
}

func openGroupAncestors(g LinuxGroupFS, ctx context.Context, name string, fd int) (int, error) {
	chain := []string{}

	seen := map[string]bool{name: true}
	for p := g.Parents[name]; p != ""; p = g.Parents[p] {
		if !token.MatchString(p) || seen[p] || len(chain) >= 32 {
			_ = unix.Close(fd)
			return -1, errors.New("invalid group ancestry")
		}

		seen[p] = true
		chain = append(chain, p)
	}

	for i := len(chain) - 1; i >= 0; i-- {
		parent := chain[i]
		if err := g.Verify(ctx, g.Root, parent); err != nil {
			_ = unix.Close(fd)
			return -1, err
		}

		next, e := unix.Openat(fd, parent, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
		_ = unix.Close(fd)

		if errors.Is(e, unix.ENOENT) {
			return -1, errParentAbsent
		}

		if e != nil {
			return -1, e
		}

		fd = next
	}

	return fd, nil
}

func (g LinuxGroupFS) Present(ctx context.Context, name string) (bool, error) {
	root, err := g.open(ctx, name)
	if err != nil {
		if errors.Is(err, errParentAbsent) {
			return false, nil
		}

		return false, err
	}
	defer func() { _ = unix.Close(root) }()

	var stat unix.Stat_t

	err = unix.Fstatat(root, name, &stat, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, unix.ENOENT) {
		return false, nil
	}

	if err != nil {
		return false, err
	}

	if stat.Mode&unix.S_IFMT != unix.S_IFDIR {
		return false, errors.New("group is not a directory")
	}

	return true, nil
}

func (g LinuxGroupFS) Create(ctx context.Context, name string) error {
	root, err := g.open(ctx, name)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(root) }()

	if err := unix.Mkdirat(root, name, 0o755); err != nil {
		return err
	}

	return ctx.Err()
}

func (g LinuxGroupFS) Remove(ctx context.Context, name string) error {
	root, err := g.open(ctx, name)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(root) }()

	dir, err := unix.Openat(root, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}

	defer func() { _ = unix.Close(dir) }()

	if err := verifyCgroupProcsEmpty(ctx, dir); err != nil {
		return err
	}

	if err := verifyDirectoryIdentity(root, dir, name); err != nil {
		return err
	}

	if err = unix.Unlinkat(root, name, unix.AT_REMOVEDIR); err != nil {
		return fmt.Errorf("remove cgroup: %w", err)
	}

	return nil
}

func verifyCgroupProcsEmpty(ctx context.Context, dir int) error {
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

	return validateEmptyCgroup(ctx, raw)
}

func verifyDirectoryIdentity(root, dir int, name string) error {
	var opened, current unix.Stat_t
	if err := unix.Fstat(dir, &opened); err != nil {
		return err
	}

	if err := unix.Fstatat(root, name, &current, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}

	if opened.Dev != current.Dev || opened.Ino != current.Ino {
		return errors.New("cgroup directory changed")
	}

	return nil
}

func validateEmptyCgroup(ctx context.Context, raw []byte) error {
	if len(raw) > 1<<20 || strings.TrimSpace(string(raw)) != "" {
		return errors.New("cgroup is not empty")
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	return nil
}

func readController(dir int, name string) (string, error) {
	fd, err := unix.Openat(dir, name, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return "", err
	}

	f := os.NewFile(uintptr(fd), name)
	defer func() { _ = f.Close() }()

	b, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil {
		return "", err
	}

	if len(b) > 4096 {
		return "", errors.New("controller value too large")
	}

	return strings.TrimSpace(string(b)), nil
}

func writeController(dir int, name, value string) error {
	fd, err := unix.Openat(dir, name, unix.O_WRONLY|unix.O_NONBLOCK|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}

	f := os.NewFile(uintptr(fd), name)

	_, err = f.WriteString(value)
	if e := f.Close(); err == nil {
		err = e
	}

	return err
}

func configAt(dir int) (tuning.GroupConfig, error) {
	var c tuning.GroupConfig

	weight, err := readController(dir, "cpu.weight")
	if err != nil {
		return c, err
	}

	c.Weight, err = strconv.Atoi(weight)
	if err != nil {
		return c, err
	}

	c.CPUMax, err = readController(dir, "cpu.max")
	if err != nil {
		return c, err
	}

	c.CPUSet, err = readController(dir, "cpuset.cpus")
	if err != nil {
		return c, err
	}

	subtree, err := readController(dir, "cgroup.subtree_control")
	if err != nil {
		return c, err
	}

	for _, x := range strings.Fields(subtree) {
		if x == fieldCpu {
			c.Subtree = true
		}
	}

	data, err := json.Marshal(c)
	if err != nil {
		return c, err
	}

	if err := tuning.Validate(tuning.Resource{Kind: tuning.CgroupConfig, Name: "config"}, data); err != nil {
		return c, err
	}

	return c, nil
}

func (g LinuxGroupFS) configDir(ctx context.Context, name string) (parentFD, groupFD int, resultErr error) {
	parent, err := g.open(ctx, name)
	if err != nil {
		return -1, -1, err
	}

	dir, err := unix.Openat(parent, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		_ = unix.Close(parent)
		return -1, -1, err
	}

	return parent, dir, nil
}

func (g LinuxGroupFS) ReadConfig(ctx context.Context, name string) (tuning.GroupConfig, error) {
	parent, dir, err := g.configDir(ctx, name)
	if err != nil {
		return tuning.GroupConfig{}, err
	}
	defer func() { _ = unix.Close(parent) }()
	defer func() { _ = unix.Close(dir) }()

	config, err := configAt(dir)
	if err != nil {
		return tuning.GroupConfig{}, err
	}

	if err := g.Verify(ctx, g.Root, name); err != nil {
		return tuning.GroupConfig{}, err
	}

	var opened, current unix.Stat_t
	if err := unix.Fstat(dir, &opened); err != nil {
		return tuning.GroupConfig{}, err
	}

	if err := unix.Fstatat(parent, name, &current, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return tuning.GroupConfig{}, err
	}

	if opened.Dev != current.Dev || opened.Ino != current.Ino {
		return tuning.GroupConfig{}, errors.New("group changed during configuration read")
	}

	return config, nil
}

func (g LinuxGroupFS) WriteConfig(
	ctx context.Context,
	name string,
	before, after tuning.GroupConfig,
	key string,
) error {
	if key == "" {
		return errors.New("missing operation key")
	}

	if err := validateGroupConfigWrite(name, after); err != nil {
		return err
	}

	parent, dir, err := g.configDir(ctx, name)
	if err != nil {
		return err
	}

	defer func() { _ = unix.Close(parent) }()
	defer func() { _ = unix.Close(dir) }()

	if err := verifyControllerBefore(dir, before); err != nil {
		return err
	}

	write := func(file, value string) error { return writeControllerChecked(ctx, dir, file, value) }
	if err := writeChangedCgroupSettings(before, after, write); err != nil {
		return err
	}

	if err := g.Verify(ctx, g.Root, name); err != nil {
		return err
	}

	if err := verifyConfigDirectory(parent, dir, name); err != nil {
		return err
	}

	return verifyControllerReadback(dir, after)
}

func validateGroupConfigWrite(name string, after tuning.GroupConfig) error {
	data, err := json.Marshal(after)
	if err != nil {
		return err
	}

	return tuning.Validate(tuning.Resource{Kind: tuning.CgroupConfig, Name: name}, data)
}

func writeControllerChecked(ctx context.Context, dir int, file, value string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	return writeController(dir, file, value)
}

func verifyControllerBefore(dir int, before tuning.GroupConfig) error {
	current, err := configAt(dir)
	if err != nil {
		return err
	}

	if current != before {
		return errors.New("controller before-image changed")
	}

	return nil
}

func verifyControllerReadback(dir int, after tuning.GroupConfig) error {
	current, err := configAt(dir)
	if err != nil {
		return err
	}

	if current != after {
		return errors.New("controller readback mismatch")
	}

	return nil
}

func verifyConfigDirectory(parent, dir int, name string) error {
	var opened, current unix.Stat_t
	if err := unix.Fstat(dir, &opened); err != nil {
		return err
	}

	if err := unix.Fstatat(parent, name, &current, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}

	if opened.Dev != current.Dev || opened.Ino != current.Ino {
		return errors.New("group changed during configuration")
	}

	return nil
}

func writeChangedCgroupSettings(before, after tuning.GroupConfig, write func(file string, value string) error) error {
	if before.CPUSet != after.CPUSet {
		if err := write("cpuset.cpus", after.CPUSet); err != nil {
			return err
		}
	}

	if before.Weight != after.Weight {
		if err := write("cpu.weight", strconv.Itoa(after.Weight)); err != nil {
			return err
		}
	}

	if before.CPUMax != after.CPUMax {
		if err := write("cpu.max", after.CPUMax); err != nil {
			return err
		}
	}

	if before.Subtree != after.Subtree {
		value := "-cpu"
		if after.Subtree {
			value = "+cpu"
		}

		if err := write("cgroup.subtree_control", value); err != nil {
			return err
		}
	}

	return nil
}
