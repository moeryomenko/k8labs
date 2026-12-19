// cpu-phase7-cgroup reads explicitly rooted CPU cgroup observations.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/moeryomenko/k8labs/internal/experiment/collector"
	"github.com/moeryomenko/k8labs/internal/guest/tuning"
)

type observation struct {
	Supported bool   `json:"supported"`
	Raw       string `json:"raw,omitempty"`
	Value     any    `json:"value,omitempty"`
}

func parse(name, text string) (any, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, errors.New("empty CPU value")
	}
	switch name {
	case "cpu.stat":
		return tuning.ReadCPUStat(strings.NewReader(text))
	case "cpu.pressure":
		return collector.ParsePressure(strings.NewReader(text))
	case "cpu.max":
		return parseCPUMax(text)
	case "cpu.uclamp.min", "cpu.uclamp.max":
		return parseUclamp(text)
	case "cpu.weight.nice":
		v, e := strconv.ParseInt(text, 10, 64)
		if e != nil || v < -20 || v > 19 {
			return nil, errors.New("invalid nice")
		}
		return v, nil
	default:
		return parseCPUScalar(name, text)
	}
}

func parseCPUScalar(name, text string) (any, error) {
	v, e := strconv.ParseUint(text, 10, 64)
	if e != nil {
		return nil, e
	}
	if name == "cpu.weight" && (v < 1 || v > 10000) {
		return nil, errors.New("invalid weight")
	}
	if name == "cpu.idle" && v > 1 {
		return nil, errors.New("invalid idle")
	}
	return v, nil
}

func parseUclamp(text string) (any, error) {
	if text == "max" {
		return text, nil
	}
	v, e := strconv.ParseFloat(text, 64)
	if e != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 100 {
		return nil, errors.New("invalid uclamp")
	}
	return v, nil
}

func parseCPUMax(text string) (any, error) {
	f := strings.Fields(text)
	if len(f) != 2 {
		return nil, errors.New("invalid cpu.max")
	}
	period, e := strconv.ParseUint(f[1], 10, 64)
	if e != nil || period < 1000 || period > 1000000 {
		return nil, errors.New("invalid CPU period")
	}
	var quota *uint64
	var cores *float64
	if f[0] != "max" {
		q, e := strconv.ParseUint(f[0], 10, 64)
		if e != nil || q < 1000 {
			return nil, errors.New("invalid CPU quota")
		}
		quota = &q
		c := float64(q) / float64(period)
		cores = &c
	}
	return map[string]any{"quota": quota, "period": period, "cpu_cores": cores}, nil
}

func readAt(dir int, name string) (value string, err error) {
	fd, err := unix.Openat2(
		dir,
		name,
		&unix.OpenHow{
			Flags:   unix.O_RDONLY | unix.O_NONBLOCK | unix.O_CLOEXEC,
			Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS,
		},
	)
	if err != nil {
		return "", err
	}
	f := os.NewFile(uintptr(fd), name)
	defer func() { err = errors.Join(err, f.Close()) }()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("CPU observation is not a regular file")
	}
	raw, err := io.ReadAll(io.LimitReader(f, (1<<20)+1))
	if err != nil {
		return "", err
	}
	if len(raw) > 1<<20 {
		return "", errors.New("CPU observation too large")
	}
	return strings.TrimSpace(string(raw)), nil
}

func inspect(root, group string) (map[string]any, error) { return inspectWithHook(root, group, nil) }

func inspectWithHook(root, group string, hook func() error) (result map[string]any, err error) {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root || !filepath.IsLocal(group) ||
		filepath.Clean(group) != group ||
		group == "." {
		return nil, errors.New("provide --root /absolute/cgroup-root and --group relative/group")
	}
	rootFD, err := unix.Open(root, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, unix.Close(rootFD)) }()
	var rootBefore unix.Stat_t
	if err := unix.Fstat(rootFD, &rootBefore); err != nil {
		return nil, err
	}
	openGroup := func() (int, error) {
		return unix.Openat2(
			rootFD,
			group,
			&unix.OpenHow{
				Flags:   unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC,
				Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS,
			},
		)
	}
	groupFD, err := openGroup()
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, unix.Close(groupFD)) }()
	var before unix.Stat_t
	if err := unix.Fstat(groupFD, &before); err != nil {
		return nil, err
	}
	if hook != nil {
		if err := hook(); err != nil {
			return nil, err
		}
	}
	controllers, e := readAt(rootFD, "cgroup.controllers")
	if e != nil {
		return nil, e
	}
	subtree, e := readAt(rootFD, "cgroup.subtree_control")
	if e != nil {
		return nil, e
	}
	out := map[string]observation{}
	for _, name := range []string{"cpu.max", "cpu.max.burst", "cpu.weight", "cpu.weight.nice", "cpu.stat", "cpu.pressure", "cpu.idle", "cpu.uclamp.min", "cpu.uclamp.max"} {
		value, e := readAt(groupFD, name)
		if errors.Is(e, os.ErrNotExist) {
			out[name] = observation{}
			continue
		}
		if e != nil {
			return nil, e
		}
		parsed, e := parse(name, value)
		if e != nil {
			return nil, fmt.Errorf("%s: %w", name, e)
		}
		out[name] = observation{true, value, parsed}
	}
	checkFD, err := openGroup()
	if err != nil {
		return nil, err
	}
	var after unix.Stat_t
	statErr := unix.Fstat(checkFD, &after)
	closeErr := unix.Close(checkFD)
	if statErr != nil || closeErr != nil {
		return nil, errors.Join(statErr, closeErr)
	}
	if before.Dev != after.Dev || before.Ino != after.Ino {
		return nil, errors.New("group changed while reading")
	}
	checkRoot, err := unix.Open(root, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	var rootAfter unix.Stat_t
	statErr = unix.Fstat(checkRoot, &rootAfter)
	closeErr = unix.Close(checkRoot)
	if statErr != nil || closeErr != nil {
		return nil, errors.Join(statErr, closeErr)
	}
	if rootBefore.Dev != rootAfter.Dev || rootBefore.Ino != rootAfter.Ino {
		return nil, errors.New("root changed while reading")
	}
	return map[string]any{
		"scope":                           "explicit rooted observation; ownership and continuity unverified",
		"group":                           group,
		"controllers_available":           strings.Fields(controllers),
		"controllers_enabled_in_children": strings.Fields(subtree),
		"cpu_files":                       out,
	}, nil
}

func run(args []string, out io.Writer) error {
	f := flag.NewFlagSet("cpu-phase7-cgroup", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	root := f.String("root", "", "")
	group := f.String("group", "", "")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return errors.New("invalid arguments")
	}
	v, err := inspect(*root, *group)
	if err != nil {
		return err
	}
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, bytes.NewReader(append(data, '\n')))
	return err
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Println("Usage: cpu-phase7-cgroup --root /absolute/cgroup-root --group relative/group")
			return
		}
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
