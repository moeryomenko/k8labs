// Package placement replays synthetic placement observations without a cluster.
package placement

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"
)

type Latency struct {
	UID          string    `json:"uid"`
	Milliseconds int64     `json:"milliseconds"`
	Created      time.Time `json:"created"`
	Scheduled    time.Time `json:"scheduled"`
	Source       string    `json:"source"`
	Precision    string    `json:"precision"`
	Censored     bool      `json:"censored"`
}
type Result struct {
	Bound     int       `json:"bound"`
	Rejected  int       `json:"rejected"`
	Latencies []Latency `json:"latencies"`
	Simulated bool      `json:"simulated"`
}
type Pod struct {
	Metadata struct {
		Name     string    `json:"name"`
		UID      string    `json:"uid"`
		Creation time.Time `json:"creationTimestamp"`
	} `json:"metadata"`
	Spec struct {
		Node string `json:"nodeName"`
	} `json:"spec"`
	Status struct {
		Conditions []struct {
			Type       string    `json:"type"`
			Status     string    `json:"status"`
			Reason     string    `json:"reason"`
			Message    string    `json:"message"`
			Transition time.Time `json:"lastTransitionTime"`
		} `json:"conditions"`
	} `json:"status"`
}

// ValidateCapacityRejections requires each unscheduled pod to report that
// every eligible worker failed for CPU capacity alone. Call only when the
// scheduler considered exactly the supplied eligible workers.
func ValidateCapacityRejections(pods []Pod, eligibleWorkers int) error {
	if eligibleWorkers < 1 {
		return errors.New("missing eligible workers")
	}

	prefix := fmt.Sprintf("0/%d nodes are available: %d Insufficient cpu.", eligibleWorkers, eligibleWorkers)
	rejections := 0

	for _, pod := range pods {
		if pod.Spec.Node != "" {
			continue
		}

		if err := requireCapacityCondition(prefix, pod); err != nil {
			return err
		}

		rejections++
	}

	if rejections != 3 {
		return fmt.Errorf("expected three capacity rejections")
	}

	return nil
}

func requireCapacityCondition(prefix string, pod Pod) error {
	found := false

	for _, condition := range pod.Status.Conditions {
		if condition.Type == valuePodScheduled && condition.Status == conditionFalse &&
			condition.Reason == valueUnschedulable {
			suffix := strings.TrimSpace(strings.TrimPrefix(condition.Message, prefix))
			if found || !strings.HasPrefix(condition.Message, prefix) ||
				(suffix != "" && !strings.HasPrefix(suffix, "preemption:")) {
				return fmt.Errorf("non-capacity or mixed rejection for %s", pod.Metadata.Name)
			}

			found = true
		}
	}

	if !found {
		return fmt.Errorf("missing rejection for %s", pod.Metadata.Name)
	}

	return nil
}

// ValidateCapacityRejectionsWithControlPlane accepts only three CPU-exhausted
// workers plus the explicitly excluded control-plane node. Any other scheduler
// predicate or a missing reason invalidates the observation.
func ValidateCapacityRejectionsWithControlPlane(pods []Pod) error {
	rejections := 0

	for _, pod := range pods {
		if pod.Spec.Node != "" {
			continue
		}

		if err := validateControlPlaneRejectionPod(pod); err != nil {
			return err
		}

		rejections++
	}

	if rejections != 3 {
		return errors.New("expected three capacity rejections")
	}

	return nil
}

func validateControlPlaneRejectionPod(pod Pod) error {
	found := false

	for _, condition := range pod.Status.Conditions {
		if condition.Type != valuePodScheduled || condition.Status != conditionFalse ||
			condition.Reason != valueUnschedulable {
			continue
		}

		if found {
			return errors.New("duplicate rejection condition")
		}

		found = true
		message, _, _ := strings.Cut(condition.Message, ". preemption:")

		message = strings.TrimSuffix(message, ".")
		if err := validateControlPlaneRejection(pod, message); err != nil {
			return err
		}
	}

	if !found {
		return fmt.Errorf("missing rejection for %s", pod.Metadata.Name)
	}

	return nil
}

func validateControlPlaneRejection(pod Pod, message string) error {
	const prefix = "0/4 nodes are available: "
	if !strings.HasPrefix(message, prefix) {
		return fmt.Errorf("unexpected scheduler population for %s", pod.Metadata.Name)
	}

	cpu, excluded := false, false

	for part := range strings.SplitSeq(strings.TrimPrefix(message, prefix), ", ") {
		switch part {
		case "3 Insufficient cpu":
			if cpu {
				return errors.New("duplicate CPU reason")
			}

			cpu = true
		case "1 node(s) didn't match Pod's node affinity/selector",
			"1 node(s) didn't satisfy plugin(s) [NodeAffinity]",
			"1 node(s) had untolerated taint(s)":
			if excluded {
				return errors.New("duplicate control-plane exclusion")
			}

			excluded = true
		default:
			return fmt.Errorf("unexpected scheduler rejection %q", part)
		}
	}

	if !cpu || !excluded {
		return errors.New("capacity and control-plane exclusion not both verified")
	}

	return nil
}

type fixture struct {
	Synthetic     bool                       `json:"synthetic"`
	ExistingUsage map[string]json.RawMessage `json:"existing_usage"`
	Workers       []struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
		Status struct {
			Allocatable map[string]string `json:"allocatable"`
		} `json:"status"`
	} `json:"workers"`
	Capacity struct {
		Submitted []string `json:"submitted"`
		Observed  []Pod    `json:"observed"`
	} `json:"capacity"`
}

// Reduce validates a complete watch snapshot against the UIDs returned by create.
// A rejection requires uninterrupted observations for at least ten seconds and
// independently established capacity exhaustion.
func Reduce(
	created map[string]string,
	workers []string,
	snapshots [][]Pod,
	elapsed time.Duration,
	capacityExhausted bool,
) (Result, error) {
	return reduce(created, workers, snapshots, elapsed, capacityExhausted, false)
}

func reduce(
	created map[string]string,
	workers []string,
	snapshots [][]Pod,
	elapsed time.Duration,
	capacityExhausted, knownControlPlane bool,
) (Result, error) {
	r := Result{Simulated: true, Latencies: []Latency{}}
	if len(workers) != 3 {
		return r, errors.New("placement requires exactly three eligible workers")
	}

	eligible := map[string]bool{}
	if err := validateObservationInputs(created, workers, snapshots, eligible); err != nil {
		return r, err
	}

	if err := validateSnapshotContinuity(created, snapshots, elapsed); err != nil {
		return r, err
	}

	states := map[string]string{}

	hasRejectionMessage := hasManagedRejection(created, snapshots)
	for _, snapshot := range snapshots {
		if err := validateRejectionSnapshot(created, workers, knownControlPlane, hasRejectionMessage, snapshot); err != nil {
			return r, err
		}

		for _, p := range snapshot {
			uid, ok := created[p.Metadata.Name]
			if !ok {
				continue
			}

			state, scheduled, stateErr := classifyPodPlacement(eligible, p)
			if stateErr != nil {
				return r, stateErr
			}

			if err := validatePlacementState(states, p, uid, state); err != nil {
				return r, err
			}

			states[uid] = state
			_ = scheduled
		}
	}

	return summarizeFinalPlacement(created, snapshots, capacityExhausted, r, states)
}

func summarizeFinalPlacement(
	created map[string]string,
	snapshots [][]Pod,
	capacityExhausted bool,
	r Result,
	states map[string]string,
) (Result, error) {
	for _, p := range snapshots[len(snapshots)-1] {
		uid, ok := created[p.Metadata.Name]
		if !ok {
			continue
		}

		if states[uid] == statusRejected {
			if !capacityExhausted {
				return r, errors.New("capacity not established")
			}

			r.Rejected++

			continue
		}

		t, tErr := scheduledTransition(p)
		if tErr != nil {
			return r, tErr
		}

		d := t.Sub(p.Metadata.Creation)
		r.Bound++
		r.Latencies = append(
			r.Latencies,
			Latency{
				UID:          uid,
				Milliseconds: d.Milliseconds(),
				Created:      p.Metadata.Creation,
				Scheduled:    t,
				Source:       "kubernetes pod timestamps",
				Precision:    "1s",
				Censored:     d < time.Second,
			},
		)
	}

	return r, nil
}

func validatePlacementState(states map[string]string, p Pod, uid, state string) error {
	if state == statusRejected && p.Spec.Node != "" {
		return errors.New("inconsistent pod state")
	}

	if state == "" {
		return errors.New("unresolved or unexpected pod condition")
	}

	if prev := states[uid]; prev != "" && prev != state {
		return errors.New("unstable observation")
	}

	return nil
}

func validateRejectionSnapshot(
	created map[string]string,
	workers []string,
	knownControlPlane, hasRejectionMessage bool,
	snapshot []Pod,
) error {
	if hasRejectionMessage || knownControlPlane {
		managed := make([]Pod, 0, len(created))
		for _, pod := range snapshot {
			if _, ok := created[pod.Metadata.Name]; ok {
				managed = append(managed, pod)
			}
		}

		var err error
		if knownControlPlane {
			err = ValidateCapacityRejectionsWithControlPlane(managed)
		} else {
			err = ValidateCapacityRejections(managed, len(workers))
		}

		if err != nil {
			return err
		}
	}

	return nil
}

func classifyPodPlacement(eligible map[string]bool, p Pod) (state string, scheduled time.Time, err error) {
	for _, c := range p.Status.Conditions {
		if c.Type == valuePodScheduled {
			if state != "" {
				return "", time.Time{}, errors.New("duplicate scheduled condition")
			}

			if c.Status == "True" {
				state = "bound"
				scheduled = c.Transition
			} else if c.Status == conditionFalse && c.Reason == valueUnschedulable {
				state = statusRejected
			}
		}
	}

	if state == "bound" && !eligible[p.Spec.Node] {
		return "", time.Time{}, errors.New("bound to ineligible worker")
	}

	return state, scheduled, nil
}

func scheduledTransition(p Pod) (time.Time, error) {
	var t time.Time

	for _, c := range p.Status.Conditions {
		if c.Type == valuePodScheduled && c.Status == "True" {
			t = c.Transition
		}
	}

	if t.IsZero() || p.Metadata.Creation.IsZero() || t.Before(p.Metadata.Creation) {
		return time.Time{}, errors.New("invalid timestamps")
	}

	return t, nil
}

func validateSnapshotContinuity(created map[string]string, snapshots [][]Pod, elapsed time.Duration) error {
	for _, snapshot := range snapshots {
		seen := map[string]bool{}

		for _, p := range snapshot {
			uid, ok := created[p.Metadata.Name]
			if !ok {
				continue
			}

			if uid != p.Metadata.UID || seen[uid] {
				return fmt.Errorf("UID mismatch or duplicate for %s", p.Metadata.Name)
			}

			seen[uid] = true
		}

		if len(seen) != len(created) {
			return errors.New("missing managed UID")
		}
	}
	// Stability requires explicit repeated observations, not a single snapshot.
	if elapsed < 10*time.Second || len(snapshots) < 2 {
		return errors.New("insufficient continuous observation")
	}

	return nil
}

func validateObservationInputs(
	created map[string]string,
	workers []string,
	snapshots [][]Pod,
	eligible map[string]bool,
) error {
	for _, w := range workers {
		if w == "" || eligible[w] {
			return errors.New("invalid worker binding")
		}

		eligible[w] = true
	}

	if len(created) == 0 || len(snapshots) == 0 {
		return errors.New("missing creates or observations")
	}

	uids := map[string]bool{}
	for name, uid := range created {
		if name == "" || uid == "" || uids[uid] {
			return errors.New("invalid create response")
		}

		uids[uid] = true
	}

	return nil
}

func hasManagedRejection(created map[string]string, snapshots [][]Pod) bool {
	for _, snapshot := range snapshots {
		for _, pod := range snapshot {
			if _, managed := created[pod.Metadata.Name]; !managed {
				continue
			}

			for _, condition := range pod.Status.Conditions {
				if condition.Type == valuePodScheduled && condition.Status == conditionFalse &&
					condition.Reason == valueUnschedulable &&
					condition.Message != "" {
					return true
				}
			}
		}
	}

	return false
}

// Simulation contains explicit inputs derived from a synthetic snapshot.
type Simulation struct {
	Workers           []string
	Slots             map[string]int
	Pods              []Pod
	Creates           map[string]string
	CapacityExhausted bool
}

// PrepareSimulation validates the synthetic inputs and derives fake slot evidence.
func PrepareSimulation(data []byte) (Simulation, error) {
	var f fixture
	if err := json.Unmarshal(data, &f); err != nil {
		return Simulation{}, err
	}

	if !f.Synthetic {
		return Simulation{}, errors.New("fixture must be synthetic")
	}

	if len(f.Workers) != 3 {
		return Simulation{}, errors.New("placement requires exactly three eligible workers")
	}

	if len(f.ExistingUsage) != 0 {
		return Simulation{}, errors.New("unsupported existing usage evidence")
	}

	out := Simulation{
		Workers:           []string{},
		Slots:             map[string]int{},
		Pods:              f.Capacity.Observed,
		Creates:           map[string]string{},
		CapacityExhausted: true,
	}
	byName := map[string]string{}
	counts := map[string]int{}

	for _, p := range f.Capacity.Observed {
		if _, exists := byName[p.Metadata.Name]; exists {
			return Simulation{}, errors.New("duplicate pod name")
		}

		byName[p.Metadata.Name] = p.Metadata.UID
		if p.Spec.Node != "" {
			counts[p.Spec.Node]++
		}
	}

	for _, name := range f.Capacity.Submitted {
		if _, exists := out.Creates[name]; exists {
			return Simulation{}, errors.New("duplicate submitted name")
		}

		out.Creates[name] = byName[name]
	}

	return calculateWorkerSlots(&f, out, counts)
}

func calculateWorkerSlots(f *fixture, out Simulation, counts map[string]int) (Simulation, error) {
	for _, w := range f.Workers {
		name := w.Metadata.Name
		if name == "" {
			return Simulation{}, errors.New("empty worker name")
		}

		if _, exists := out.Slots[name]; exists {
			return Simulation{}, errors.New("duplicate worker name")
		}

		cpu, err := resource.ParseQuantity(w.Status.Allocatable["cpu"])
		if err != nil {
			return Simulation{}, fmt.Errorf("invalid CPU: %w", err)
		}

		mem, err := resource.ParseQuantity(w.Status.Allocatable["memory"])
		if err != nil {
			return Simulation{}, fmt.Errorf("invalid memory: %w", err)
		}

		n := cpu.MilliValue() / 500
		if m := mem.Value() / (256 * 1024 * 1024); m < n {
			n = m
		}

		if n <= 0 || int64(counts[name]) != n {
			out.CapacityExhausted = false
		}

		out.Workers = append(out.Workers, name)
		out.Slots[name] = int(n)
	}

	return out, nil
}

// Replay simulates create responses and an uninterrupted fake watch of one
// synthetic snapshot. Repeated observations do not prove live convergence.
func Replay(ctx context.Context, data []byte) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}

	sim, err := PrepareSimulation(data)
	if err != nil {
		return Result{}, err
	}

	events := make([]Observation, 11)
	for i := range events {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}

		events[i] = Observation{At: time.Duration(i) * time.Second, Pods: sim.Pods}
	}

	r, err := Watch(sim.Creates, sim.Workers, events, sim.CapacityExhausted)
	if err != nil {
		return r, err
	}

	if r.Bound != 12 || r.Rejected != 3 {
		return Result{}, errors.New("capacity outcome must contain 12 bound and 3 rejected pods")
	}

	return r, nil
}

// Observation is a timestamped fake watch snapshot. Expiry means a relist is
// needed and breaks continuity, even if a subsequent relist contains the UIDs.
type Observation struct {
	At      time.Duration
	Pods    []Pod
	Expired bool
}

// Watch validates a continuous sequence of snapshots taken at intervals of at
// most one second. A gap or watch expiration invalidates the stability window.
func Watch(created map[string]string, workers []string, events []Observation, capacityExhausted bool) (Result, error) {
	return watch(created, workers, events, capacityExhausted, false)
}

// WatchWithControlPlane is restricted to a caller-verified cluster containing
// exactly three eligible workers and one known excluded control-plane node.
func WatchWithControlPlane(
	created map[string]string,
	workers []string,
	events []Observation,
	capacityExhausted bool,
) (Result, error) {
	return watch(created, workers, events, capacityExhausted, true)
}

func watch(
	created map[string]string,
	workers []string,
	events []Observation,
	capacityExhausted, knownControlPlane bool,
) (Result, error) {
	if len(events) < 2 {
		return Result{}, errors.New("insufficient watch observations")
	}

	snapshots := make([][]Pod, 0, len(events))
	for i, e := range events {
		if e.Expired {
			return Result{}, errors.New("watch expired; continuous evidence lost")
		}

		if i > 0 && (e.At <= events[i-1].At || e.At-events[i-1].At > time.Second) {
			return Result{}, errors.New("watch observation gap")
		}

		snapshots = append(snapshots, e.Pods)
	}

	return reduce(created, workers, snapshots, events[len(events)-1].At-events[0].At, capacityExhausted, knownControlPlane)
}

// CheckTopology includes empty eligible domains in the maximum skew.
func CheckTopology(domains []string, counts map[string]int, maxSkew int) error {
	if len(domains) == 0 || maxSkew < 0 {
		return errors.New("invalid topology")
	}

	return validateTopologySkew(domains, counts, maxSkew)
}

func validateTopologySkew(domains []string, counts map[string]int, maxSkew int) error {
	seen := map[string]bool{}
	minimum, maximum := int(^uint(0)>>1), 0

	for _, d := range domains {
		if d == "" || seen[d] || counts[d] < 0 {
			return errors.New("invalid topology domain")
		}

		seen[d] = true

		n := counts[d]
		if n < minimum {
			minimum = n
		}

		if n > maximum {
			maximum = n
		}
	}

	for d := range counts {
		if !seen[d] {
			return errors.New("ineligible topology domain")
		}
	}

	if maximum-minimum > maxSkew {
		return errors.New("topology skew exceeds contract")
	}

	return nil
}

// ValidateProfile must run after restart and before dispatching the burst.
func ValidateProfile(expected, observed string) error {
	if expected == "" || observed != expected {
		return errors.New("scheduler profile drift; restore baseline")
	}

	return nil
}
