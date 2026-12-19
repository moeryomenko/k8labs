package cpuobserver

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"regexp"
	"strings"
	"time"

	"golang.org/x/sys/unix"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	klabels "k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"
)

// ExpectedPod is supplied by the owning runner after observing the Pod UID.
// A name or label alone is not sufficient to authorize a target.
type ExpectedPod struct {
	UID    string
	Name   string
	RunID  string
	CellID string
}

var (
	podUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	crioID  = regexp.MustCompile(`^cri-o://[0-9a-f]{64}$`)
)

func directoryAt(root int, p string) (bool, error) {
	fd, err := unix.Openat2(
		root,
		p,
		&unix.OpenHow{
			Flags:   unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC,
			Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS,
		},
	)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}

	if err != nil {
		return false, err
	}

	return true, unix.Close(fd)
}

// KubernetesTargets obtains a fresh bounded Pod list from the explicitly
// supplied client and selects only runner-authorized UIDs. It recognizes the
// systemd/CRI-O layout only and rejects unsupported or ambiguous state. A list
// does not prove continuity after it returns; live admission must fence identity
// and account for collection loss independently.
func KubernetesTargets(
	ctx context.Context,
	client kubernetes.Interface,
	root, namespace, node string,
	expected []ExpectedPod,
) (output []Target, retErr error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	wanted, runID, wantedErr := indexExpectedPods(client, namespace, node, expected)
	if wantedErr != nil {
		return nil, wantedErr
	}

	fd, err := unix.Open(root, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}

	defer func() { retErr = errors.Join(retErr, unix.Close(fd)) }()

	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	targets, err := collectKubernetesTargets(ctx, client, fd, namespace, node, runID, wanted)
	if err != nil {
		return nil, err
	}

	return targets, nil
}

func collectKubernetesTargets(
	ctx context.Context,
	client kubernetes.Interface,
	fd int,
	namespace, node, runID string,
	wanted map[string]ExpectedPod,
) ([]Target, error) {
	opts := metav1.ListOptions{
		FieldSelector: fields.OneTermEqualSelector("spec.nodeName", node).String(),
		LabelSelector: klabels.Set{"cpu-limits.k8labs.io/run-id": runID}.AsSelector().String(),
		Limit:         500,
	}
	seenUID := map[string]bool{}
	tokens := map[string]bool{}
	revision := ""

	var targets []Target

	for page := 0; page < 32; page++ {
		list, e := client.CoreV1().Pods(namespace).List(ctx, opts)
		if e != nil {
			return nil, e
		}

		if e := ctx.Err(); e != nil {
			return nil, e
		}

		revision, e = validateKubernetesPodListPage(list, revision)
		if e != nil {
			return nil, e
		}

		if err := appendKubernetesPageTargets(fd, namespace, node, list, wanted, seenUID, &targets); err != nil {
			return nil, err
		}

		if list.Continue == "" {
			if !allWantedPodsSeen(wanted, seenUID) {
				return nil, errors.New("expected Pod missing")
			}

			return targets, nil
		}

		if tokens[list.Continue] {
			return nil, errors.New("repeated Pod list continuation")
		}

		tokens[list.Continue] = true
		opts.Continue = list.Continue
	}

	return nil, errors.New("pod list page limit exceeded")
}

func validateKubernetesPodListPage(list *corev1.PodList, revision string) (string, error) {
	if list == nil || list.ResourceVersion == "" {
		return "", errors.New("pod list lacks resource version")
	}

	if revision == "" {
		revision = list.ResourceVersion
	} else if revision != list.ResourceVersion {
		return "", errors.New("pod list resource version changed")
	}

	if len(list.Items) > 500 {
		return "", errors.New("oversized Pod list page")
	}

	return revision, nil
}

func appendKubernetesPageTargets(
	fd int,
	namespace, node string,
	list *corev1.PodList,
	wanted map[string]ExpectedPod,
	seenUID map[string]bool,
	targets *[]Target,
) error {
	for i := range list.Items {
		pod := &list.Items[i]
		id := string(pod.UID)

		want, ok := wanted[id]
		if !ok {
			continue
		}

		if seenUID[id] {
			return errors.New("duplicate observed UID")
		}

		seenUID[id] = true
		if err := appendKubernetesTargetsForPod(fd, namespace, node, pod, id, want, targets); err != nil {
			return err
		}

		if len(*targets) > 1024 {
			return errors.New("too many cgroup targets")
		}
	}

	return nil
}

func allWantedPodsSeen(wanted map[string]ExpectedPod, seenUID map[string]bool) bool {
	for id := range wanted {
		if !seenUID[id] {
			return false
		}
	}

	return true
}

func appendKubernetesTargetsForPod(
	fd int,
	namespace, node string,
	pod *corev1.Pod,
	id string,
	want ExpectedPod,
	targets *[]Target,
) error {
	if err := validateTargetPod(namespace, node, pod, want); err != nil {
		return err
	}

	qosPath, podPath, err := kubernetesPodCgroupPaths(pod, id)
	if err != nil {
		return err
	}

	if err := requireKubernetesDirectories(fd, qosPath, podPath); err != nil {
		return err
	}

	base := Target{
		UID:       id,
		Namespace: namespace,
		Pod:       pod.Name,
		QoS:       string(pod.Status.QOSClass),
		CellID:    want.CellID,
	}
	qosTarget := base
	qosTarget.Level = "qos_slice"
	qosTarget.Path = qosPath
	*targets = append(*targets, qosTarget)
	podTarget := base
	podTarget.Level = "pod_slice"
	podTarget.Path = podPath
	*targets = append(*targets, podTarget)

	statuses, statusesErr := indexContainerStatuses(pod)
	if statusesErr != nil {
		return statusesErr
	}

	return appendKubernetesContainerTargets(fd, pod, podPath, base, statuses, targets)
}

func kubernetesPodCgroupPaths(pod *corev1.Pod, id string) (qosPath, podPath string, err error) {
	qosPath = "kubepods.slice"
	prefix := "kubepods"

	switch pod.Status.QOSClass {
	case corev1.PodQOSGuaranteed:
	case corev1.PodQOSBurstable:
		qosPath = path.Join(qosPath, "kubepods-burstable.slice")
		prefix = "kubepods-burstable"
	case corev1.PodQOSBestEffort:
		qosPath = path.Join(qosPath, "kubepods-besteffort.slice")
		prefix = "kubepods-besteffort"
	default:
		return "", "", errors.New("unknown Pod QoS")
	}

	podPath = path.Join(qosPath, prefix+"-pod"+strings.ReplaceAll(id, "-", "_")+".slice")

	return qosPath, podPath, nil
}

func requireKubernetesDirectories(fd int, paths ...string) error {
	for _, p := range paths {
		ok, e := directoryAt(fd, p)
		if e != nil {
			return e
		}

		if !ok {
			return fmt.Errorf("required cgroup directory missing: %s", p)
		}
	}

	return nil
}

func appendKubernetesContainerTargets(
	fd int,
	pod *corev1.Pod,
	podPath string,
	base Target,
	statuses map[string]*corev1.ContainerStatus,
	targets *[]Target,
) error {
	for i := range pod.Spec.Containers {
		container := &pod.Spec.Containers[i]

		s, ok := statuses[container.Name]
		if !ok {
			return errors.New("missing container status")
		}

		delete(statuses, container.Name)

		scope := path.Join(podPath, "crio-"+strings.TrimPrefix(s.ContainerID, "cri-o://")+".scope")

		exists, e := directoryAt(fd, scope)
		if e != nil {
			return e
		}

		if !exists {
			return errors.New("container scope missing")
		}

		t := base
		t.Container = container.Name
		t.Level = fieldContainerScope
		t.Path = scope
		*targets = append(*targets, t)
		leaf := path.Join(scope, "container")

		exists, e = directoryAt(fd, leaf)
		if e != nil {
			return e
		}

		if exists {
			t.Level = "container_leaf"
			t.Path = leaf
			*targets = append(*targets, t)
		}
	}

	if len(statuses) != 0 {
		return errors.New("unexpected container status")
	}

	return nil
}

func indexExpectedPods(
	client kubernetes.Interface,
	namespace, node string,
	expected []ExpectedPod,
) (wanted map[string]ExpectedPod, runID string, err error) {
	if client == nil || len(expected) == 0 || len(expected) > 256 || len(validation.IsDNS1123Label(namespace)) != 0 ||
		len(validation.IsDNS1123Subdomain(node)) != 0 {
		return nil, "", errors.New("explicit client, namespace, node and expected Pods are required")
	}

	wanted = map[string]ExpectedPod{}
	for _, p := range expected {
		if err := validateExpectedPod(wanted, p); err != nil {
			return nil, "", err
		}

		if runID == "" {
			runID = p.RunID
		} else if runID != p.RunID {
			return nil, "", errors.New("mixed expected run IDs")
		}

		wanted[p.UID] = p
	}

	return wanted, runID, nil
}

func validateExpectedPod(wanted map[string]ExpectedPod, p ExpectedPod) error {
	if !podUUID.MatchString(p.UID) || len(validation.IsDNS1123Subdomain(p.Name)) != 0 || p.RunID == "" || p.CellID == "" ||
		len(validation.IsValidLabelValue(p.RunID)) != 0 ||
		len(validation.IsValidLabelValue(p.CellID)) != 0 {
		return errors.New("invalid expected Pod identity")
	}

	if _, ok := wanted[p.UID]; ok {
		return errors.New("duplicate expected UID")
	}

	return nil
}

func indexContainerStatuses(pod *corev1.Pod) (map[string]*corev1.ContainerStatus, error) {
	if len(pod.Spec.Containers) == 0 || len(pod.Spec.Containers) != len(pod.Status.ContainerStatuses) {
		return nil, errors.New("container inventory incomplete")
	}

	statuses := map[string]*corev1.ContainerStatus{}
	ids := map[string]bool{}

	for i := range pod.Status.ContainerStatuses {
		s := &pod.Status.ContainerStatuses[i]
		if _, ok := statuses[s.Name]; ok || !s.Ready || s.State.Running == nil || !crioID.MatchString(s.ContainerID) ||
			ids[s.ContainerID] {
			return nil, errors.New("ambiguous or unready container")
		}

		statuses[s.Name] = s
		ids[s.ContainerID] = true
	}

	return statuses, nil
}

func validateTargetPod(namespace, node string, pod *corev1.Pod, want ExpectedPod) error {
	if pod.Namespace != namespace || pod.Name != want.Name || pod.Spec.NodeName != node || pod.DeletionTimestamp != nil ||
		pod.ResourceVersion == "" ||
		pod.Status.Phase != corev1.PodRunning ||
		pod.Labels["cpu-limits.k8labs.io/run-id"] != want.RunID ||
		pod.Labels["cpu-limits.k8labs.io/cell-id"] != want.CellID {
		return errors.New("pod identity or state does not match expected")
	}

	if err := validateTargetPodReadiness(pod); err != nil {
		return err
	}

	return nil
}

func validateTargetPodReadiness(pod *corev1.Pod) error {
	readyConditions := 0

	for _, condition := range pod.Status.Conditions {
		if condition.Type == corev1.PodReady {
			readyConditions++

			if condition.Status != corev1.ConditionTrue {
				return errors.New("pod is not ready")
			}
		}
	}

	if readyConditions != 1 {
		return errors.New("pod readiness is absent or ambiguous")
	}

	return nil
}
