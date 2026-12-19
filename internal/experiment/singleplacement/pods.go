package singleplacement

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"

	"github.com/moeryomenko/k8labs/internal/experiment/evidence"
	"github.com/moeryomenko/k8labs/internal/experiment/fixture"
	"github.com/moeryomenko/k8labs/internal/experiment/placement"
	"github.com/moeryomenko/k8labs/internal/experiment/podwatch"
)

type podJournal struct {
	Namespace       string               `json:"namespace"`
	NamespaceUID    types.UID            `json:"namespace_uid"`
	RunID           string               `json:"run_id"`
	OwnerID         string               `json:"owner_id"`
	Planned         []string             `json:"planned"`
	Names           []string             `json:"attempted"`
	Created         map[string]types.UID `json:"created"`
	CleanupVerified bool                 `json:"cleanup_verified"`
}

type podRun struct {
	Pods                             coreclient.PodInterface
	Namespaces                       coreclient.NamespaceInterface
	Nodes                            coreclient.NodeInterface
	Namespace                        string
	NamespaceUID                     types.UID
	RunID, OwnerID, Scheduler, Image string
	Workers                          []string
	ExpectedNodes                    map[string]types.UID
	WorkerBootIDs                    map[string]string
	ControlPlane                     string
	CPUMillicores                    int64
	Directory                        string
}

const (
	pauseRoot     = "sha256:ee6521f290b2168b6e0935a181d4cff9be1ac3f505666ef0e3c98fae8199917a"
	pauseManifest = "sha256:7c38f24774e3cbd906d2d33c38354ccf787635581c122965132c9bd309754d4a"
	pauseID       = "sha256:873ed75102791e5b0b8a7fcd41606c92fcec98d56d05ead4ac5131650004c136"
)

func verifiedReady(p corev1.Pod, expectedImage string) bool {
	if p.Status.Phase != corev1.PodRunning || len(p.Spec.Containers) != 1 || p.Spec.Containers[0].Image != expectedImage ||
		len(p.Status.ContainerStatuses) != 1 ||
		!p.Status.ContainerStatuses[0].Ready {
		return false
	}

	return verifiedImageAndReady(p)
}

func verifiedImageAndReady(p corev1.Pod) bool {
	imageID := p.Status.ContainerStatuses[0].ImageID
	if !strings.HasSuffix(imageID, pauseRoot) && !strings.HasSuffix(imageID, pauseManifest) &&
		!strings.HasSuffix(imageID, pauseID) {
		return false
	}

	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
			return true
		}
	}

	return false
}

func (r podRun) verifyNodes(ctx context.Context) error {
	if r.Nodes == nil || len(r.ExpectedNodes) != 4 || r.ControlPlane == "" {
		return errors.New("missing exact node binding")
	}

	return validateNodePopulation(r, ctx)
}

func validateNodePopulation(r podRun, ctx context.Context) error {
	list, err := r.Nodes.List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}

	if len(list.Items) != 4 {
		return errors.New("unexpected node population")
	}

	for nodeIndex := range list.Items {
		node := &list.Items[nodeIndex]

		control, controlErr := validateNodeIdentity(r, node)
		if controlErr != nil {
			return controlErr
		}

		if !control {
			if node.Spec.Unschedulable || r.WorkerBootIDs[node.Name] == "" ||
				r.WorkerBootIDs[node.Name] != node.Status.NodeInfo.BootID {
				return fmt.Errorf("worker state changed: %s", node.Name)
			}

			if err := validateWorkerReadiness(node); err != nil {
				return err
			}
		}
	}

	return nil
}

func validateNodeIdentity(r podRun, node *corev1.Node) (bool, error) {
	uid, ok := r.ExpectedNodes[node.Name]
	if !ok || uid == "" || uid != node.UID {
		return false, fmt.Errorf("node identity changed: %s", node.Name)
	}

	_, control := node.Labels[controlPlaneLabel]
	if control != (node.Name == r.ControlPlane) {
		return false, fmt.Errorf("node role changed: %s", node.Name)
	}

	if control &&
		(len(node.Spec.Taints) != 1 || node.Spec.Taints[0].Key != controlPlaneLabel || node.Spec.Taints[0].Value != "" || node.Spec.Taints[0].Effect != corev1.TaintEffectNoSchedule) {
		return false, errors.New("control-plane taint differs")
	}

	return control, nil
}

func validateWorkerReadiness(node *corev1.Node) error {
	ready := false

	for _, condition := range node.Status.Conditions {
		if condition.Type == corev1.NodeReady && condition.Status == corev1.ConditionTrue {
			ready = true
		}
	}

	if !ready {
		return fmt.Errorf("worker not ready: %s", node.Name)
	}

	for _, taint := range node.Spec.Taints {
		if taint.Effect == corev1.TaintEffectNoSchedule || taint.Effect == corev1.TaintEffectNoExecute {
			return fmt.Errorf("worker tainted: %s", node.Name)
		}
	}

	return nil
}

func (r podRun) verifyNamespace(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	ns, err := r.Namespaces.Get(ctx, r.Namespace, metav1.GetOptions{})
	if err != nil {
		return err
	}

	if ns.UID != r.NamespaceUID || ns.Labels[fixture.RunLabel] != r.RunID || ns.Labels[fixture.OwnerLabel] != r.OwnerID {
		return errors.New("namespace ownership changed")
	}

	return nil
}

type cleanupTarget struct {
	name  string
	bound bool
}

// cleanupPods is safe to call with an independently bounded cleanup context.
// Missing create replies are not adopted. A foreign, unknown or replaced UID
// blocks deletion and leaves the durable journal unverified.
func (r podRun) cleanupPods(ctx context.Context, j *podJournal) error {
	if err := r.verifyNamespace(ctx); err != nil {
		return err
	}

	targets, err := r.cleanupTargets(ctx, j)
	if err != nil {
		return err
	}

	sort.SliceStable(targets, func(i, j int) bool { return !targets[i].bound && targets[j].bound })

	for _, target := range targets {
		if err := r.deleteOwnedPod(ctx, j.Created[target.name], target.name); err != nil {
			return err
		}
	}

	return r.verifyNamespace(ctx)
}

func (r podRun) cleanupTargets(ctx context.Context, j *podJournal) ([]cleanupTarget, error) {
	var targets []cleanupTarget

	for _, name := range j.Names {
		// A create with no acknowledged UID may still commit after a 404.
		// Without a server-side fence, absence at one instant cannot prove it
		// was never created, so keep the journal unverified.
		if j.Created[name] == "" {
			return nil, fmt.Errorf("create outcome has no acknowledged UID: %s", name)
		}

		pod, err := r.Pods.Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}

		if err != nil {
			return nil, err
		}

		if r.uncertainPod(pod, j.Created[name]) {
			return nil, fmt.Errorf("pod ownership or UID uncertain: %s", name)
		}

		targets = append(targets, cleanupTarget{name: name, bound: pod.Spec.NodeName != ""})
	}

	return targets, nil
}

func (r podRun) uncertainPod(pod *corev1.Pod, created types.UID) bool {
	return pod.Labels[fixture.RunLabel] != r.RunID || pod.Labels[fixture.OwnerLabel] != r.OwnerID || pod.UID == "" ||
		created == "" || created != pod.UID
}

func (r podRun) deleteOwnedPod(ctx context.Context, uid types.UID, name string) error {
	if err := r.deletePodWithRetry(ctx, uid, name); err != nil {
		return err
	}

	return r.waitForPodGone(ctx, uid, name)
}

func (r podRun) deletePodWithRetry(ctx context.Context, uid types.UID, name string) error {
	for {
		if err := r.verifyNamespace(ctx); err != nil {
			return err
		}

		pod, err := r.Pods.Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return nil
		}

		if err != nil {
			return err
		}

		if !r.ownedPod(pod, uid) {
			return fmt.Errorf("pod ownership or UID changed: %s", name)
		}

		retry, err := r.deletePodPreconditions(ctx, name, uid, pod)
		if err != nil {
			return err
		}

		if !retry {
			return nil
		}
	}
}

func (r podRun) ownedPod(pod *corev1.Pod, uid types.UID) bool {
	return pod.UID == uid && pod.Labels[fixture.RunLabel] == r.RunID &&
		pod.Labels[fixture.OwnerLabel] == r.OwnerID
}

func (r podRun) deletePodPreconditions(
	ctx context.Context,
	name string,
	uid types.UID,
	pod *corev1.Pod,
) (bool, error) {
	rv, zero := pod.ResourceVersion, int64(0)
	if rv == "" {
		return false, errors.New("missing pod resource version")
	}

	err := r.Pods.Delete(
		ctx,
		name,
		metav1.DeleteOptions{
			GracePeriodSeconds: &zero,
			Preconditions:      &metav1.Preconditions{UID: &uid, ResourceVersion: &rv},
		},
	)
	if apierrors.IsConflict(err) {
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}

		return true, nil
	}

	if err != nil && !apierrors.IsNotFound(err) {
		return false, err
	}

	return false, nil
}

func (r podRun) waitForPodGone(ctx context.Context, uid types.UID, name string) error {
	for {
		current, e := r.Pods.Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(e) {
			return nil
		}

		if e != nil {
			return e
		}

		if !r.ownedPod(current, uid) {
			return fmt.Errorf("pod replaced while deleting %s", name)
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (r podRun) journal(j podJournal) error {
	return evidence.WriteJSON(filepath.Join(r.Directory, "pods-journal.json"), j)
}

// runPods opens the actual watch before submitting each Pod once. The durable
// journal precedes all creates and is retained on uncertain cleanup.
func (r podRun) runPods(ctx context.Context) (result placement.Result, err error) {
	if err := r.validatePodRun(ctx); err != nil {
		return result, err
	}

	names := plannedPodNames()

	stream, err := podwatch.Start(ctx, r.Pods, r.Namespace, names)
	if err != nil {
		return result, err
	}
	defer stream.Close()

	j, err := r.initializePodJournal(names)
	if err != nil {
		return result, err
	}

	defer func() { err = r.finishCleanup(&j, err) }()

	if err := r.createPods(ctx, &j, names); err != nil {
		return result, err
	}

	if err := stream.Bind(j.Created); err != nil {
		return result, err
	}

	return r.observe(ctx, stream, names, j.Created)
}

func (r podRun) validatePodRun(ctx context.Context) error {
	if r.invalidPodRunConfig() {
		return errors.New("invalid pod run")
	}

	if err := r.verifyNamespace(ctx); err != nil {
		return err
	}

	if err := r.verifyNodes(ctx); err != nil {
		return err
	}

	return r.verifyNoPods(ctx)
}

func (r podRun) invalidPodRunConfig() bool {
	return r.Pods == nil || r.Namespaces == nil || r.CPUMillicores < 1 || len(r.Workers) != 3 ||
		!filepath.IsAbs(r.Directory)
}

func (r podRun) verifyNoPods(ctx context.Context) error {
	list, err := r.Pods.List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}

	if len(list.Items) != 0 {
		return errors.New("qualification namespace not empty")
	}

	return nil
}

func plannedPodNames() []string {
	names := make([]string, 15)
	for i := range names {
		names[i] = fmt.Sprintf("placement-%02d", i+1)
	}

	return names
}

func (r podRun) initializePodJournal(names []string) (podJournal, error) {
	j := podJournal{
		Namespace:    r.Namespace,
		NamespaceUID: r.NamespaceUID,
		RunID:        r.RunID,
		OwnerID:      r.OwnerID,
		Planned:      names,
		Names:        []string{},
		Created:      make(map[string]types.UID),
	}

	marker, err := json.Marshal(j)
	if err != nil {
		return podJournal{}, err
	}

	if err := evidence.WriteNewBytes(filepath.Join(r.Directory, "pods-intent.json"), append(marker, 10)); err != nil {
		return podJournal{}, err
	}

	if err := r.journal(j); err != nil {
		return podJournal{}, err
	}

	return j, nil
}

func (r podRun) finishCleanup(j *podJournal, err error) error {
	cleanup, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	if e := r.cleanupPods(cleanup, j); e != nil {
		return errors.Join(err, fmt.Errorf("cleanup unverified: %w", e))
	}

	j.CleanupVerified = true
	if e := r.journal(*j); e != nil {
		return errors.Join(err, fmt.Errorf("record cleanup: %w", e))
	}

	return err
}

func (r podRun) createPods(ctx context.Context, j *podJournal, names []string) error {
	for _, name := range names {
		if err := r.verifyNamespace(ctx); err != nil {
			return err
		}

		j.Names = append(j.Names, name)
		if err := r.journal(*j); err != nil {
			return err
		}

		created, e := r.Pods.Create(ctx, r.plannedPod(name), metav1.CreateOptions{})
		if apierrors.IsAlreadyExists(e) {
			j.Names = j.Names[:len(j.Names)-1]
			if saveErr := r.journal(*j); saveErr != nil {
				return errors.Join(e, saveErr)
			}

			return fmt.Errorf("create %s conflicted: %w", name, e)
		}

		if e != nil {
			return fmt.Errorf("create %s uncertain: %w", name, e)
		}

		if created.UID == "" {
			return errors.New("create returned no UID")
		}

		j.Created[name] = created.UID
		if err := r.journal(*j); err != nil {
			return err
		}
	}

	return nil
}

func (r podRun) plannedPod(name string) *corev1.Pod {
	return &corev1.Pod{
		Name:      name,
		Namespace: r.Namespace,
		Labels:    map[string]string{fixture.RunLabel: r.RunID, fixture.OwnerLabel: r.OwnerID},
		Spec: corev1.PodSpec{
			SchedulerName:                 r.Scheduler,
			AutomountServiceAccountToken:  new(false),
			RestartPolicy:                 corev1.RestartPolicyNever,
			TerminationGracePeriodSeconds: new(int64(0)),
			Affinity:                      workerAffinity(r.Workers),
			Containers: []corev1.Container{
				{
					Name:            "pause",
					Image:           r.Image,
					ImagePullPolicy: corev1.PullNever,
					Resources: corev1.ResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceCPU:    *resource.NewMilliQuantity(r.CPUMillicores, resource.DecimalSI),
							corev1.ResourceMemory: *resource.NewQuantity(MemoryBytes, resource.BinarySI),
						},
					},
				},
			},
		},
	}
}

func workerAffinity(workers []string) *corev1.Affinity {
	terms := make([]corev1.NodeSelectorTerm, 0, len(workers))
	for _, name := range workers {
		terms = append(
			terms,
			corev1.NodeSelectorTerm{
				MatchFields: []corev1.NodeSelectorRequirement{
					{Key: "metadata.name", Operator: corev1.NodeSelectorOpIn, Values: []string{name}},
				},
			},
		)
	}

	return &corev1.Affinity{
		NodeAffinity: &corev1.NodeAffinity{
			RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{NodeSelectorTerms: terms},
		},
	}
}

type observeWindow struct {
	start        time.Time
	last         time.Time
	observations []placement.Observation
}

func (r podRun) observe(
	ctx context.Context,
	stream *podwatch.Session,
	names []string,
	uids map[string]types.UID,
) (placement.Result, error) {
	states := make(map[string]corev1.Pod)

	var window observeWindow
	for {
		if err := ingestEvent(ctx, stream, pollWait(window.last), states); err != nil {
			return placement.Result{}, err
		}

		ready, err := r.checkReady(names, states, &window)
		if err != nil {
			return placement.Result{}, err
		}

		if !ready {
			continue
		}

		snapshot, skip, err := snapshotForWindow(&window, names, states)
		if err != nil {
			return placement.Result{}, err
		}

		if skip {
			continue
		}

		done, err := recordObservation(ctx, r, &window, snapshot)
		if err != nil {
			return placement.Result{}, err
		}

		if done {
			return writePlacementEvidence(r, names, uids, states, window.observations)
		}
	}
}

func pollWait(last time.Time) time.Duration {
	wait := 500 * time.Millisecond
	if !last.IsZero() {
		remaining := time.Until(last.Add(500 * time.Millisecond))
		if remaining <= 0 {
			wait = time.Nanosecond
		} else if remaining < wait {
			wait = remaining
		}
	}

	return wait
}

func nextWatchEvent(ctx context.Context, stream *podwatch.Session, wait time.Duration) (podwatch.Event, error) {
	poll, cancel := context.WithTimeout(ctx, wait)
	event, err := stream.Next(poll)

	cancel()

	return event, err
}

func ingestEvent(
	ctx context.Context,
	stream *podwatch.Session,
	wait time.Duration,
	states map[string]corev1.Pod,
) error {
	event, err := nextWatchEvent(ctx, stream, wait)
	if err == nil {
		states[event.Pod.Name] = event.Pod
	} else if !errors.Is(err, context.DeadlineExceeded) {
		return err
	}

	return ctx.Err()
}

func (r podRun) checkReady(
	names []string,
	states map[string]corev1.Pod,
	window *observeWindow,
) (bool, error) {
	ready, err := r.readyState(names, states)
	if err != nil {
		return false, err
	}

	if !ready {
		if !window.start.IsZero() {
			return false, errors.New("readiness or placement changed during stable window")
		}

		window.start, window.last, window.observations = time.Time{}, time.Time{}, nil
	}

	return ready, nil
}

func (r podRun) readyState(names []string, states map[string]corev1.Pod) (bool, error) {
	ready := len(states) == len(names)

	counts := make(map[string]int, len(r.Workers))
	for _, worker := range r.Workers {
		counts[worker] = 0
	}

	bound, err := countReadyBindings(r, names, states, ready, counts)
	if err != nil {
		return false, err
	}

	if bound != 12 {
		ready = false
	}

	for _, n := range counts {
		if n != 4 {
			ready = false
		}
	}

	return ready, nil
}

func snapshotForWindow(
	window *observeWindow,
	names []string,
	states map[string]corev1.Pod,
) (snapshot []placement.Pod, skip bool, err error) {
	snapshot, err = podSnapshots(names, states)
	if err != nil {
		return nil, false, err
	}

	if err := placement.ValidateCapacityRejectionsWithControlPlane(snapshot); err != nil {
		if !window.start.IsZero() {
			return nil, false, fmt.Errorf("rejection changed during stable window: %w", err)
		}

		return nil, true, nil
	}

	return snapshot, false, nil
}

func podSnapshots(names []string, states map[string]corev1.Pod) ([]placement.Pod, error) {
	var snapshot []placement.Pod

	for _, name := range names {
		b, e := json.Marshal(states[name])
		if e != nil {
			return nil, e
		}

		var pod placement.Pod
		if e := json.Unmarshal(b, &pod); e != nil {
			return nil, e
		}

		snapshot = append(snapshot, pod)
	}

	return snapshot, nil
}

func recordObservation(
	ctx context.Context,
	r podRun,
	window *observeWindow,
	snapshot []placement.Pod,
) (bool, error) {
	now := time.Now()
	if window.start.IsZero() {
		window.start = now
	}

	if !window.last.IsZero() && now.Sub(window.last) > time.Second {
		return false, errors.New("observation sampling gap")
	}

	if window.last.IsZero() || now.Sub(window.last) >= 500*time.Millisecond {
		if err := r.verifyNodes(ctx); err != nil {
			return false, err
		}

		window.observations = append(
			window.observations,
			placement.Observation{At: now.Sub(window.start), Pods: snapshot},
		)
		window.last = now
	}

	if len(window.observations) < 2 ||
		window.observations[len(window.observations)-1].At-window.observations[0].At < 10*time.Second {
		return false, nil
	}

	return true, nil
}

func countReadyBindings(
	r podRun,
	names []string,
	states map[string]corev1.Pod,
	ready bool,
	counts map[string]int,
) (int, error) {
	bound := 0

	if ready {
		for _, name := range names {
			p := states[name]
			if p.Spec.NodeName != "" {
				if _, ok := counts[p.Spec.NodeName]; !ok {
					return 0, errors.New("pod bound to foreign worker")
				}

				counts[p.Spec.NodeName]++
				scheduled := false

				for _, c := range p.Status.Conditions {
					if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionTrue {
						scheduled = true
						break
					}
				}

				if scheduled && verifiedReady(p, r.Image) {
					bound++
				}
			}
		}
	}

	return bound, nil
}

func writePlacementEvidence(
	r podRun,
	names []string,
	uids map[string]types.UID,
	states map[string]corev1.Pod,
	observations []placement.Observation,
) (placement.Result, error) {
	created := make(map[string]string, len(uids))
	for name, uid := range uids {
		created[name] = string(uid)
	}

	result, e := placement.WatchWithControlPlane(created, r.Workers, observations, true)
	if e != nil {
		return result, e
	}

	if result.Bound != 12 || result.Rejected != 3 || len(result.Latencies) != 12 {
		return result, errors.New("unexpected capacity result")
	}

	result.Simulated = false
	readyRecords := make(map[string]any)

	for _, name := range names {
		pod := states[name]
		if pod.Spec.NodeName != "" {
			readyRecords[name] = map[string]any{
				"uid":      pod.UID,
				"node":     pod.Spec.NodeName,
				"phase":    pod.Status.Phase,
				"image":    pod.Spec.Containers[0].Image,
				"image_id": pod.Status.ContainerStatuses[0].ImageID,
				"ready":    true,
			}
		}
	}

	if e := evidence.WriteJSON(filepath.Join(r.Directory, "ready.json"), readyRecords); e != nil {
		return result, e
	}

	if e := evidence.WriteJSON(filepath.Join(r.Directory, "observations.json"), map[string]any{"snapshots": observations, "result": result}); e != nil {
		return result, e
	}

	return result, nil
}
