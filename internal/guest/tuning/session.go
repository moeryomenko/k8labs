// Package tuning coordinates journaled scheduler fixture changes. It does not
// run measured workloads; callers reconcile before and after each measurement.
package tuning

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/moeryomenko/k8labs/internal/ownership"
	"github.com/moeryomenko/k8labs/internal/reconcile"
)

type Kind string

const (
	Mode         Kind = "mode"
	CPUMask      Kind = "cpu-mask"
	HostAffinity Kind = "host-affinity"
	Governor     Kind = "governor"
	Cgroup       Kind = "cgroup"
	CgroupConfig Kind = "cgroup-config"
)

// GroupConfig is the complete owned CPU controller configuration for one group.
type GroupConfig struct {
	Weight  int    `json:"weight"`
	CPUMax  string `json:"cpu_max"`
	CPUSet  string `json:"cpu_set"`
	Subtree bool   `json:"subtree"`
}

type GovernorConfig struct {
	Loaded     bool `json:"loaded"`
	IntervalMS int  `json:"interval_ms"`
	High       int  `json:"high_threshold"`
	Low        int  `json:"low_threshold"`
}

// Validate checks a tuning value before any journal or side effect is created.
func Validate(r Resource, v json.RawMessage) error { return valid(r, v) }

type Resource struct {
	Kind Kind   `json:"kind"`
	Name string `json:"name,omitempty"`
}
type Observed struct {
	Owner  ownership.Identity
	BootID string
	Value  json.RawMessage
}

// Environment must perform fresh reads and exact ownership checks. Write must
// use the supplied idempotency key and must reject changed preconditions.
type Environment interface {
	Inspect(context.Context, Resource) (Observed, error)
	Write(context.Context, Resource, json.RawMessage, json.RawMessage, string) error
	Fence(context.Context) error
}
type Session struct {
	Store  ownership.Store
	Env    Environment
	Owner  ownership.Identity
	BootID string
}
type before struct {
	Resource Resource        `json:"resource"`
	BootID   string          `json:"boot_id"`
	Value    json.RawMessage `json:"value"`
}
type preconditions struct {
	BootID  string          `json:"boot_id"`
	Desired json.RawMessage `json:"desired"`
}

var (
	groupName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
	cpuList   = regexp.MustCompile(`^\d+(?:-\d+)?(?:,\d+(?:-\d+)?)*$`)
)

func valid(r Resource, v json.RawMessage) error {
	if err := validateTuningResource(r, v); err != nil {
		return err
	}

	return validateTuningKind(r.Kind, v)
}

func validateTuningKind(kind Kind, v json.RawMessage) error {
	switch kind {
	case Mode:
		return validateMode(v)
	case CPUMask, HostAffinity:
		return validateCPUMask(v)
	case Cgroup:
		return validateCgroupState(v)
	case CgroupConfig:
		return validateCgroup(v)
	case Governor:
		return validateGovernorConfig(v)
	default:
		return errors.New("unknown tuning resource")
	}
}

func validateMode(v json.RawMessage) error {
	var x string
	if json.Unmarshal(v, &x) != nil {
		return errors.New("invalid mode")
	}

	switch x {
	case "up", "smp", "concur", "max", "tasks":
		return nil
	default:
		return errors.New("unknown mode")
	}
}

func validateCPUMask(v json.RawMessage) error {
	var x string
	if json.Unmarshal(v, &x) != nil || !validCPUList(x) {
		return errors.New("invalid CPU list")
	}

	return nil
}

func validateCgroupState(v json.RawMessage) error {
	var x string
	if json.Unmarshal(v, &x) != nil || (x != "absent" && x != "present") {
		return errors.New("invalid cgroup state")
	}

	return nil
}

func validateCgroup(v json.RawMessage) error {
	parts, err := validateGroupConfig(v)
	if err != nil {
		return err
	}

	return validateCPUPeriod(parts)
}

func validateTuningResource(r Resource, v json.RawMessage) error {
	if !json.Valid(v) {
		return errors.New("invalid tuning value")
	}

	if r.Kind == Cgroup || r.Kind == CgroupConfig {
		if !groupName.MatchString(r.Name) {
			return errors.New("invalid cgroup name")
		}
	} else if r.Name != "" {
		return errors.New("unexpected resource name")
	}

	return nil
}

func validateGovernorConfig(v json.RawMessage) error {
	var x struct {
		Loaded     *bool `json:"loaded"`
		IntervalMS int   `json:"interval_ms"`
		High       int   `json:"high_threshold"`
		Low        int   `json:"low_threshold"`
	}

	decoder := json.NewDecoder(bytes.NewReader(v))
	decoder.DisallowUnknownFields()

	if decoder.Decode(&x) != nil || x.Loaded == nil {
		return errors.New("invalid governor state")
	}

	if *x.Loaded {
		if x.IntervalMS > 0 && x.High > x.Low && x.Low >= 0 {
			return nil
		}

		return errors.New("invalid governor state")
	}

	if x.IntervalMS != 0 || x.High != 0 || x.Low != 0 {
		return errors.New("unloaded governor has parameters")
	}

	return nil
}

func validateGroupConfig(v json.RawMessage) ([]string, error) {
	var x GroupConfig

	d := json.NewDecoder(bytes.NewReader(v))
	d.DisallowUnknownFields()

	if d.Decode(&x) != nil || x.Weight < 1 || x.Weight > 10000 || (x.CPUSet != "" && !validCPUList(x.CPUSet)) {
		return nil, errors.New("invalid cgroup configuration")
	}

	parts := strings.Fields(x.CPUMax)
	if len(parts) != 2 || strings.Join(parts, " ") != x.CPUMax {
		return nil, errors.New("invalid cpu.max")
	}

	return parts, nil
}

func validateCPUPeriod(parts []string) error {
	period, e := strconv.ParseUint(parts[1], 10, 64)
	if e != nil || period < 1000 || period > 1000000 {
		return errors.New("invalid cpu.max period")
	}

	if parts[0] != "max" {
		quota, e := strconv.ParseUint(parts[0], 10, 64)
		if e != nil || quota < 1000 {
			return errors.New("invalid cpu.max quota")
		}
	}

	return nil
}

func validCPUList(s string) bool {
	if !cpuList.MatchString(s) {
		return false
	}

	previous := -1

	for p := range strings.SplitSeq(s, ",") {
		parts := strings.Split(p, "-")

		start, e := strconv.Atoi(parts[0])
		if e != nil || start <= previous || start > 1048575 {
			return false
		}

		end := start
		if len(parts) == 2 {
			end, e = strconv.Atoi(parts[1])
			if e != nil || end < start || end > 1048575 {
				return false
			}
		}

		previous = end
	}

	return true
}

func (s Session) checked(ctx context.Context, r Resource) (Observed, error) {
	if s.Env == nil || s.BootID == "" {
		return Observed{}, errors.New("missing tuning dependencies")
	}

	o, err := s.Env.Inspect(ctx, r)
	if err != nil {
		return o, err
	}

	if err := s.Owner.Match(o.Owner); err != nil {
		return o, err
	}

	if o.BootID != s.BootID {
		return o, errors.New("boot identity changed")
	}

	if err := valid(r, o.Value); err != nil {
		return o, err
	}

	return o, nil
}

func equal(a, b json.RawMessage) bool {
	var x, y any

	if !json.Valid(a) || !json.Valid(b) {
		return false
	}

	da, db := json.NewDecoder(bytes.NewReader(a)), json.NewDecoder(bytes.NewReader(b))
	da.UseNumber()
	db.UseNumber()

	if da.Decode(&x) != nil || db.Decode(&y) != nil {
		return false
	}

	aa, _ := json.Marshal(x)
	bb, _ := json.Marshal(y)

	return bytes.Equal(aa, bb)
}

// Apply writes an intent and before-image before the effect, then re-observes
// its postcondition. The caller must hold the relevant exclusive lease.
func (s Session) Apply(ctx context.Context, key string, r Resource, desired json.RawMessage) error {
	if key == "" {
		return errors.New("missing operation key")
	}

	if err := valid(r, desired); err != nil {
		return err
	}

	obs, err := s.checked(ctx, r)
	if err != nil {
		return err
	}

	prior := before{Resource: r, BootID: s.BootID, Value: obs.Value}
	conditions := preconditions{BootID: s.BootID, Desired: desired}

	records, dirty, err := s.Store.Read()
	if err != nil {
		return err
	}

	if dirty {
		return errors.New("journal is dirty")
	}

	if err := applyExistingRecord(records, key, r, s.BootID, desired, &prior); err != nil {
		return err
	}

	effect, err := s.tuningEffect(r, key, prior, desired, conditions)
	if err != nil {
		return err
	}

	return stepTuningEffect(ctx, effect)
}

func applyExistingRecord(
	records []ownership.Record,
	key string,
	r Resource,
	bootID string,
	desired json.RawMessage,
	prior *before,
) error {
	for i := range records {
		record := &records[i]
		if record.Key != key {
			continue
		}

		if err := json.Unmarshal(record.Before, prior); err != nil {
			return err
		}

		var p preconditions
		if err := json.Unmarshal(record.Preconditions, &p); err != nil {
			return err
		}

		if prior.Resource != r || prior.BootID != bootID || p.BootID != bootID || !equal(p.Desired, desired) {
			return errors.New("operation key changed")
		}

		break
	}

	return nil
}

func (s Session) tuningEffect(
	r Resource,
	key string,
	prior before,
	desired json.RawMessage,
	conditions preconditions,
) (reconcile.OwnedEffect, error) {
	beforeJSON, err := json.Marshal(prior)
	if err != nil {
		return reconcile.OwnedEffect{}, err
	}

	preJSON, err := json.Marshal(conditions)
	if err != nil {
		return reconcile.OwnedEffect{}, err
	}

	return reconcile.OwnedEffect{
		Journal: s.Store,
		Record: ownership.Record{
			Key:           key,
			Action:        "tuning/" + string(r.Kind),
			Owner:         s.Owner,
			Before:        beforeJSON,
			Preconditions: preJSON,
		},
		Inspect: func(ctx context.Context) (ownership.Identity, bool, json.RawMessage, error) {
			v, e := s.checked(ctx, r)
			if e != nil {
				return ownership.Identity{}, false, nil, e
			}

			return v.Owner, equal(v.Value, desired), v.Value, nil
		},
		Apply: func(ctx context.Context, op string) (json.RawMessage, error) {
			v, e := s.checked(ctx, r)
			if e != nil {
				return nil, e
			}

			if !equal(v.Value, prior.Value) {
				return nil, errors.New("tuning precondition changed")
			}

			if e := s.Env.Write(ctx, r, v.Value, desired, op); e != nil {
				return nil, e
			}

			return json.RawMessage(`{"applied":true}`), nil
		},
	}, nil
}

func stepTuningEffect(ctx context.Context, effect reconcile.OwnedEffect) error {
	for range 2 {
		done, err := effect.Step(ctx)
		if err != nil {
			return err
		}

		if done {
			return nil
		}
	}

	return errors.New("tuning postcondition not observed")
}

// Restore fences active work, then unwinds only this journal in reverse order.
// A failed or unverified restoration leaves the journal dirty.
func (s Session) Restore(ctx context.Context) error { return s.Store.Recover(ctx, recovery{s}) }

type recovery struct{ s Session }

func (r recovery) Fence(ctx context.Context) error {
	if r.s.Env == nil {
		return errors.New("missing environment")
	}

	return r.s.Env.Fence(ctx)
}

func (r recovery) Inspect(
	ctx context.Context,
	record ownership.Record,
) (owner ownership.Identity, complete bool, observed json.RawMessage, resultErr error) {
	var b before
	if err := json.Unmarshal(record.Before, &b); err != nil {
		return ownership.Identity{}, false, nil, err
	}

	return inspectTuningRecord(r, ctx, &record, &b)
}

func inspectTuningRecord(
	r recovery,
	ctx context.Context,
	record *ownership.Record,
	b *before,
) (resultOwner ownership.Identity, complete bool, resultObservation json.RawMessage, resultErr error) {
	if b.BootID != r.s.BootID || record.Action != "tuning/"+string(b.Resource.Kind) {
		return ownership.Identity{}, false, nil, errors.New("invalid recovery record")
	}

	if err := valid(b.Resource, b.Value); err != nil {
		return ownership.Identity{}, false, nil, err
	}

	o, err := r.s.checked(ctx, b.Resource)
	if err != nil {
		return ownership.Identity{}, false, nil, err
	}

	var p preconditions
	if err = json.Unmarshal(record.Preconditions, &p); err != nil || p.BootID != b.BootID ||
		valid(b.Resource, p.Desired) != nil {
		return ownership.Identity{}, false, nil, errors.New("invalid recovery preconditions")
	}

	if !equal(o.Value, b.Value) && !equal(o.Value, p.Desired) {
		return ownership.Identity{}, false, nil, errors.New("unexpected tuning drift")
	}

	return o.Owner, equal(o.Value, b.Value), o.Value, nil
}

func (r recovery) Restore(ctx context.Context, record ownership.Record, key string) error {
	var b before
	if err := json.Unmarshal(record.Before, &b); err != nil {
		return err
	}

	o, err := r.s.checked(ctx, b.Resource)
	if err != nil {
		return err
	}

	var p preconditions
	if err = json.Unmarshal(record.Preconditions, &p); err != nil || !equal(o.Value, p.Desired) {
		return errors.New("restore precondition changed")
	}

	if err := r.s.Env.Write(ctx, b.Resource, o.Value, b.Value, key); err != nil {
		return fmt.Errorf("restore %s: %w", b.Resource.Kind, err)
	}

	return nil
}
