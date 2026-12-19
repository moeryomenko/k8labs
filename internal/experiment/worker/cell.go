// Package worker coordinates an isolated, journaled fixture around one cell.
// It supplies no production workload dispatcher.
package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"syscall"
	"time"

	"github.com/moeryomenko/k8labs/internal/guest/tuning"
	"github.com/moeryomenko/k8labs/internal/ownership"
)

// Dispatch must return only after its work has stopped or the environment can
// fence it; Restore independently fences and verifies the owned fixture.
type Dispatch func(context.Context, string) error

type Cell struct {
	Session                                           tuning.Session
	LeaseDir, MarkerDir, Node, RunID, ID, Mode, Group string
	Groups                                            []string
	Configs                                           map[string]tuning.GroupConfig
	Governor                                          *tuning.GovernorConfig
	RequireGovernorUnloaded                           bool
	CleanupTimeout                                    time.Duration
}

var token = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)

func privateDir(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("noncanonical directory")
	}

	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}

	if resolved != path {
		return errors.New("symlink directory")
	}

	info, err := os.Lstat(path)
	if err != nil {
		return err
	}

	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode().Perm()&0o077 != 0 || int64(stat.Uid) != int64(os.Geteuid()) {
		return errors.New("directory must be private and owned")
	}

	return nil
}

func nilValue(v any) bool {
	if v == nil {
		return true
	}

	x := reflect.ValueOf(v)
	switch x.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return x.IsNil()
	}

	return false
}

// Run acquires node and run leases, journals fixture changes, writes a durable
// one-shot dispatch marker, then restores using a fresh bounded context. A
// failed cleanup leaves the journal dirty and blocks future operations.
func (c Cell) Run(ctx context.Context, dispatch Dispatch) (err error) {
	if err := validateRunStart(ctx, &c, dispatch); err != nil {
		return err
	}

	if err := validateRunStorage(&c); err != nil {
		return err
	}

	groups, err := validateRunGroups(&c)
	if err != nil {
		return err
	}

	lease, err := ownership.AcquireLease(
		ctx,
		c.LeaseDir,
		[]ownership.Scope{{Level: ownership.Node, Name: c.Node}, {Level: ownership.Run, Name: c.RunID}},
	)
	if err != nil {
		return err
	}

	defer lease.Release()

	if err := checkCellStartingState(&c, ctx, groups); err != nil {
		return err
	}
	defer func() { err = c.restoreCell(err) }()

	if err := c.applyCellMeasurement(ctx, groups); err != nil {
		return err
	}

	return dispatch(ctx, c.ID)
}

func validateRunStart(ctx context.Context, c *Cell, dispatch Dispatch) error {
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("cell requires a deadline")
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	if dispatch == nil || nilValue(c.Session.Env) || invalidCellIdentity(c) || invalidCellStorage(c) {
		return errors.New("invalid cell configuration")
	}

	return c.Session.Owner.Validate()
}

func validateRunStorage(c *Cell) error {
	for _, dir := range []string{c.LeaseDir, c.MarkerDir, filepath.Dir(c.Session.Store.Path)} {
		if err := privateDir(dir); err != nil {
			return fmt.Errorf("invalid cell directory: %w", err)
		}
	}

	info, err := os.Lstat(c.Session.Store.Path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}

		return err
	}

	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 || int64(stat.Uid) != int64(os.Geteuid()) {
		return errors.New("invalid journal file")
	}

	return nil
}

func validateRunGroups(c *Cell) ([]string, error) {
	groups, seenGroups, err := validateOwnedGroups(c)
	if err != nil {
		return nil, err
	}

	if err := validateCellConfiguration(c, seenGroups); err != nil {
		return nil, err
	}

	return groups, nil
}

func checkCellStartingState(c *Cell, ctx context.Context, groups []string) error {
	marker := filepath.Join(c.MarkerDir, c.ID+".json")
	if _, e := os.Lstat(marker); e == nil {
		return errors.New("measurement marker already exists")
	} else if !errors.Is(e, os.ErrNotExist) {
		return e
	}

	records, dirty, e := c.Session.Store.Read()
	if e != nil {
		return e
	}

	if err := validateCellPreconditions(c, ctx, records, dirty); err != nil {
		return err
	}

	return verifyGroupsAbsent(c, ctx, groups)
}

func (c Cell) restoreCell(err error) error {
	cleanup, cancel := context.WithTimeout(context.Background(), c.CleanupTimeout)
	defer cancel()

	if e := c.Session.Restore(cleanup); e != nil {
		return errors.Join(err, fmt.Errorf("restore cell: %w", e))
	}

	return err
}

func (c Cell) applyCellMeasurement(ctx context.Context, groups []string) error {
	mode, err := json.Marshal(c.Mode)
	if err != nil {
		return err
	}

	if err := c.Session.Apply(ctx, c.ID+"/mode", tuning.Resource{Kind: tuning.Mode}, mode); err != nil {
		return err
	}

	if err := applyCellConfiguration(&c, ctx, groups); err != nil {
		return err
	}

	descriptor, err := json.Marshal(map[string]string{"run_id": c.RunID, "cell_id": c.ID, "boot_id": c.Session.BootID})
	if err != nil {
		return err
	}

	marker := filepath.Join(c.MarkerDir, c.ID+".json")

	return ownership.StartMeasurement(marker, descriptor)
}

func invalidCellIdentity(c *Cell) bool {
	return !token.MatchString(c.Session.BootID) || !token.MatchString(c.Node) || !token.MatchString(c.RunID) ||
		!token.MatchString(c.ID) ||
		!token.MatchString(c.Group)
}

func invalidCellStorage(c *Cell) bool {
	return !filepath.IsAbs(c.Session.Store.Path) || filepath.Clean(c.Session.Store.Path) != c.Session.Store.Path ||
		c.CleanupTimeout <= 0 ||
		c.CleanupTimeout > time.Minute
}

func validateOwnedGroups(c *Cell) (groups []string, seenGroups map[string]bool, err error) {
	switch c.Mode {
	case "up", "smp", "concur", "max", "tasks":
	default:
		return nil, nil, errors.New("invalid cell mode")
	}

	groups = c.Groups
	if len(groups) == 0 {
		groups = []string{c.Group}
	}

	if len(groups) > 32 {
		return nil, nil, errors.New("too many owned groups")
	}

	seenGroups = map[string]bool{}
	for _, group := range groups {
		if !token.MatchString(group) || seenGroups[group] {
			return nil, nil, errors.New("invalid or duplicate owned group")
		}

		seenGroups[group] = true
	}

	if !seenGroups[c.Group] {
		return nil, nil, errors.New("default group is not owned")
	}

	return groups, seenGroups, nil
}

func verifyGroupsAbsent(c *Cell, ctx context.Context, groups []string) error {
	for _, group := range groups {
		o, e := c.Session.Env.Inspect(ctx, tuning.Resource{Kind: tuning.Cgroup, Name: group})
		if e != nil {
			return e
		}

		if e := c.Session.Owner.Match(o.Owner); e != nil {
			return e
		}

		if o.BootID != c.Session.BootID {
			return errors.New("group boot identity changed")
		}

		var state string
		if json.Unmarshal(o.Value, &state) != nil || state != statusAbsent {
			return errors.New("owned group must be absent before cell")
		}
	}

	return nil
}

func validateCellPreconditions(c *Cell, ctx context.Context, records []ownership.Record, dirty bool) error {
	if dirty {
		return errors.New("journal is dirty")
	}

	for recordIndex := range records {
		record := &records[recordIndex]
		if record.Cleanup != "verified" {
			return errors.New("journal has unresolved work")
		}
	}

	if c.RequireGovernorUnloaded {
		o, e := c.Session.Env.Inspect(ctx, tuning.Resource{Kind: tuning.Governor})
		if e != nil {
			return e
		}

		if e := c.Session.Owner.Match(o.Owner); e != nil {
			return e
		}

		if o.BootID != c.Session.BootID {
			return errors.New("governor boot identity changed")
		}

		var state tuning.GovernorConfig
		if json.Unmarshal(o.Value, &state) != nil || state.Loaded {
			return errors.New("governor must be unloaded")
		}
	}

	return nil
}

func applyCellConfiguration(c *Cell, ctx context.Context, groups []string) error {
	for _, group := range groups {
		if err := c.Session.Apply(ctx, c.ID+"/group/"+group, tuning.Resource{Kind: tuning.Cgroup, Name: group}, json.RawMessage(`"present"`)); err != nil {
			return err
		}

		if config, ok := c.Configs[group]; ok {
			data, e := json.Marshal(config)
			if e != nil {
				return e
			}

			if err := c.Session.Apply(ctx, c.ID+"/config/"+group, tuning.Resource{Kind: tuning.CgroupConfig, Name: group}, data); err != nil {
				return err
			}
		}
	}

	if c.Governor != nil {
		data, e := json.Marshal(c.Governor)
		if e != nil {
			return e
		}

		if err := c.Session.Apply(ctx, c.ID+"/governor", tuning.Resource{Kind: tuning.Governor}, data); err != nil {
			return err
		}
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	return nil
}

func validateCellConfiguration(c *Cell, seenGroups map[string]bool) error {
	if c.RequireGovernorUnloaded && c.Governor != nil {
		return errors.New("contradictory governor policy")
	}

	for name, config := range c.Configs {
		if !seenGroups[name] {
			return errors.New("configuration for unowned group")
		}

		data, e := json.Marshal(config)
		if e != nil {
			return e
		}

		if e := tuning.Validate(tuning.Resource{Kind: tuning.CgroupConfig, Name: name}, data); e != nil {
			return e
		}
	}

	if c.Governor != nil {
		data, e := json.Marshal(c.Governor)
		if e != nil {
			return e
		}

		if e := tuning.Validate(tuning.Resource{Kind: tuning.Governor}, data); e != nil {
			return e
		}
	}

	return nil
}
