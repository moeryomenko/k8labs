package lab

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"github.com/moeryomenko/k8labs/internal/ownership"
)

type labReadTransport struct {
	base   http.RoundTripper
	writes *atomic.Int64
}

func (r labReadTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		r.writes.Add(1)
	}

	return r.base.RoundTrip(req)
}

// isolatedObservedAdapter reads both disposable APIs. Effect methods are
// deliberately unavailable; this is not a production lifecycle adapter.
type isolatedObservedAdapter struct {
	management, workload *kubernetes.Clientset
	effects              atomic.Int64
	snapshotName         string
}

func (a *isolatedObservedAdapter) Observe(ctx context.Context, _ Goal) (Observation, error) {
	managementNS, err := a.management.CoreV1().Namespaces().Get(ctx, "kube-system", metav1.GetOptions{})
	if err != nil {
		return Observation{}, err
	}

	workloadNS, err := a.workload.CoreV1().Namespaces().Get(ctx, "kube-system", metav1.GetOptions{})
	if err != nil {
		return Observation{}, err
	}

	if managementNS.UID == workloadNS.UID {
		return Observation{}, errors.New("planes share identity")
	}

	reservation, err := a.management.AppsV1().Deployments("default").Get(ctx, "reservation", metav1.GetOptions{})
	if err != nil {
		return Observation{}, err
	}

	sentinel, err := a.workload.CoreV1().ConfigMaps("default").Get(ctx, "sentinel", metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return Observation{}, err
	}

	sentinelVerified := err == nil && sentinel.UID != "" && sentinel.Data[stateKey] == statusHealthy
	owner := ownership.Identity{
		Installation: reservation.Labels["installation"],
		Network:      string(workloadNS.UID),
		ClusterUID:   string(managementNS.UID),
		OwnerUID:     string(reservation.UID),
		Generation:   reservation.Generation,
	}
	observation := Observation{
		Known:            true,
		Owner:            owner,
		Healthy:          reservation.Labels[stateKey] == statusHealthy && sentinelVerified,
		SentinelVerified: sentinelVerified,
		ManagementReady:  true,
		WorkloadReady:    true,
	}

	if a.snapshotName != "" {
		snapshot, e := a.management.CoreV1().ConfigMaps("default").Get(ctx, a.snapshotName, metav1.GetOptions{})
		if e != nil {
			return Observation{}, e
		}

		generation, e := strconv.ParseInt(snapshot.Data["owner_generation"], 10, 64)
		if e != nil {
			return Observation{}, e
		}

		observation.NamedSnapshot = a.snapshotName
		observation.RestoredSnapshotID = reservation.Annotations["restored-snapshot"]
		observation.VerifiedSnapshotID = snapshot.Name
		observation.SnapshotAvailable = snapshot.Data["available"] == trueText
		observation.SnapshotVerified = snapshot.Data["verified"] == trueText
		observation.SnapshotScope = snapshot.Data["scope"]
		observation.SnapshotPlanDigest = snapshot.Data["plan_sha256"]
		observation.SnapshotOwner = ownership.Identity{
			Installation: snapshot.Data["owner_installation"],
			Network:      snapshot.Data["owner_network"],
			ClusterUID:   snapshot.Data["owner_cluster_uid"],
			OwnerUID:     snapshot.Data["owner_uid"],
			Generation:   generation,
		}
	}

	return observation, nil
}

func (a *isolatedObservedAdapter) Intent(
	context.Context,
	Decision,
) (before, preconditions json.RawMessage, resultErr error) {
	a.effects.Add(1)
	return nil, nil, errors.New("effects unavailable")
}

func (a *isolatedObservedAdapter) InspectEffect(
	context.Context,
	Decision,
) (owner ownership.Identity, complete bool, observed json.RawMessage, resultErr error) {
	a.effects.Add(1)
	return ownership.Identity{}, false, nil, errors.New("effects unavailable")
}

func (a *isolatedObservedAdapter) ApplyEffect(context.Context, Decision, string) (json.RawMessage, error) {
	a.effects.Add(1)
	return nil, errors.New("effects unavailable")
}

func TestL01IsolatedHealthyUpNoop(t *testing.T)      { isolatedTwoAPIExecutor(t, false) }
func TestL03IsolatedForeignReservation(t *testing.T) { isolatedTwoAPIExecutor(t, true) }

func isolatedTwoAPIExecutor(t *testing.T, foreign bool) {
	t.Helper()

	if os.Getenv("K8LABS_ISOLATED_SCHEDULER_TEST") != "1" {
		t.Skip("opt-in isolated qualification")
	}

	interfaces, err := net.Interfaces()
	if err != nil || len(interfaces) != 2 {
		t.Fatal("isolated network required")
	}

	names := map[string]bool{}
	for _, i := range interfaces {
		names[i.Name] = true
	}

	if !names["lo"] || !names["isolated0"] {
		t.Fatal("isolated network required")
	}

	uidMap, err := os.ReadFile("/proc/self/uid_map")
	if err != nil || strings.Contains(string(uidMap), "4294967295") {
		t.Fatal("isolated user namespace required")
	}

	assets := os.Getenv("K8LABS_ENVTEST_ASSETS")
	if !filepath.IsAbs(assets) {
		t.Fatal("absolute assets required")
	}

	start := func() (*rest.Config, *kubernetes.Clientset) {
		t.Helper()

		existing := false
		e := &envtest.Environment{
			BinaryAssetsDirectory:    assets,
			UseExistingCluster:       &existing,
			ControlPlaneStartTimeout: 45 * time.Second,
			ControlPlaneStopTimeout:  15 * time.Second,
		}

		cfg, err := e.Start()
		if err != nil {
			t.Fatal(err)
		}

		t.Cleanup(func() {
			if e := e.Stop(); e != nil {
				t.Error(e)
			}
		})

		c, err := kubernetes.NewForConfig(cfg)
		if err != nil {
			t.Fatal(err)
		}

		return cfg, c
	}
	managementConfig, setupManagement := start()
	workloadConfig, setupWorkload := start()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	managementNS, err := setupManagement.CoreV1().Namespaces().Get(ctx, "kube-system", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}

	workloadNS, err := setupWorkload.CoreV1().Namespaces().Get(ctx, "kube-system", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}

	reservation := &appsv1.Deployment{
		Name:   "reservation",
		Labels: map[string]string{"installation": labName, stateKey: statusHealthy},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{appLabel: testOperation}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{appLabel: testOperation}},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{Name: testOperation, Image: "example.invalid/no-kubelet"}},
				},
			},
		},
	}

	reservation, err = setupManagement.AppsV1().Deployments("default").Create(ctx, reservation, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}

	_, err = setupWorkload.CoreV1().
		ConfigMaps("default").
		Create(ctx, &corev1.ConfigMap{Name: "sentinel", Data: map[string]string{stateKey: statusHealthy}}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}

	if managementNS.UID == workloadNS.UID || reservation.UID == "" || reservation.Generation < 1 {
		t.Fatal("independent observed identities missing")
	}

	owner := ownership.Identity{
		Installation: labName,
		Network:      string(workloadNS.UID),
		ClusterUID:   string(managementNS.UID),
		OwnerUID:     string(reservation.UID),
		Generation:   reservation.Generation,
	}

	var writes atomic.Int64

	monitored := func(cfg *rest.Config) *kubernetes.Clientset {
		t.Helper()

		copy := rest.CopyConfig(cfg)
		copy.WrapTransport = func(base http.RoundTripper) http.RoundTripper { return labReadTransport{base, &writes} }

		c, e := kubernetes.NewForConfig(copy)
		if e != nil {
			t.Fatal(e)
		}

		return c
	}
	adapter := &isolatedObservedAdapter{management: monitored(managementConfig), workload: monitored(workloadConfig)}
	dir := t.TempDir()

	locks := filepath.Join(dir, "locks")
	if err = os.Mkdir(locks, 0o700); err != nil {
		t.Fatal(err)
	}

	executor := Executor{
		LeaseDir:     locks,
		JournalPath:  filepath.Join(dir, "journal.json"),
		PlanDigest:   strings.Repeat("a", 64),
		OperationKey: "isolated",
		Owner:        owner,
		Adapter:      adapter,
	}
	if !foreign {
		if err = executor.Run(ctx, Up); err != nil {
			t.Fatalf("L01 healthy plain Up: %v", err)
		}

		if adapter.effects.Load() != 0 || writes.Load() != 0 {
			t.Fatal("L01 no-op produced effects or API writes")
		}

		return
	}

	reservation, err = setupManagement.AppsV1().Deployments("default").Get(ctx, "reservation", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}

	reservation.Labels["installation"] = secondLabName

	reservation, err = setupManagement.AppsV1().Deployments("default").Update(ctx, reservation, metav1.UpdateOptions{})
	if err != nil {
		t.Fatal(err)
	}

	if err = executor.Run(ctx, Up); err == nil {
		t.Fatal("L03 foreign reservation accepted")
	}

	if adapter.effects.Load() != 0 || writes.Load() != 0 {
		t.Fatal("L03 foreign reservation produced effects or API writes")
	}

	after, err := setupManagement.AppsV1().Deployments("default").Get(ctx, "reservation", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}

	if after.UID != reservation.UID || after.Generation != reservation.Generation ||
		after.Labels["installation"] != secondLabName {
		t.Fatal("reservation changed during blocked run")
	}

	t.Logf("independent API UIDs verified; effects=%d HTTP writes=%d", adapter.effects.Load(), writes.Load())
}

func TestL09IsolatedRestoredManagementWithoutSentinel(t *testing.T) {
	if os.Getenv("K8LABS_ISOLATED_SCHEDULER_TEST") != "1" {
		t.Skip("opt-in isolated qualification")
	}

	interfaces, err := net.Interfaces()
	if err != nil || len(interfaces) != 2 {
		t.Fatal("isolated network required")
	}

	names := map[string]bool{}
	for _, i := range interfaces {
		names[i.Name] = true
	}

	if !names["lo"] || !names["isolated0"] {
		t.Fatal("isolated network required")
	}

	uidMap, err := os.ReadFile("/proc/self/uid_map")
	if err != nil || strings.Contains(string(uidMap), "4294967295") {
		t.Fatal("isolated user namespace required")
	}

	assets := os.Getenv("K8LABS_ENVTEST_ASSETS")
	if !filepath.IsAbs(assets) {
		t.Fatal("absolute assets required")
	}

	start := func() (*rest.Config, *kubernetes.Clientset) {
		t.Helper()

		existing := false
		e := &envtest.Environment{
			BinaryAssetsDirectory:    assets,
			UseExistingCluster:       &existing,
			ControlPlaneStartTimeout: 45 * time.Second,
			ControlPlaneStopTimeout:  15 * time.Second,
		}

		cfg, e1 := e.Start()
		if e1 != nil {
			t.Fatal(e1)
		}

		t.Cleanup(func() {
			if e2 := e.Stop(); e2 != nil {
				t.Error(e2)
			}
		})

		c, e1 := kubernetes.NewForConfig(cfg)
		if e1 != nil {
			t.Fatal(e1)
		}

		return cfg, c
	}
	managementConfig, setupManagement := start()
	workloadConfig, setupWorkload := start()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	managementNS, err := setupManagement.CoreV1().Namespaces().Get(ctx, "kube-system", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}

	workloadNS, err := setupWorkload.CoreV1().Namespaces().Get(ctx, "kube-system", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}

	if managementNS.UID == workloadNS.UID {
		t.Fatal("API identities not distinct")
	}

	reservation := &appsv1.Deployment{
		Name:        "reservation",
		Labels:      map[string]string{"installation": labName, stateKey: statusHealthy},
		Annotations: map[string]string{"restored-snapshot": commandSnapshot},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{appLabel: testOperation}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{appLabel: testOperation}},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{Name: testOperation, Image: "example.invalid/no-kubelet"}},
				},
			},
		},
	}

	reservation, err = setupManagement.AppsV1().Deployments("default").Create(ctx, reservation, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}

	owner := ownership.Identity{
		Installation: labName,
		Network:      string(workloadNS.UID),
		ClusterUID:   string(managementNS.UID),
		OwnerUID:     string(reservation.UID),
		Generation:   reservation.Generation,
	}

	snapshot := &corev1.ConfigMap{
		Name: commandSnapshot,
		Data: map[string]string{
			"available":          trueText,
			"verified":           trueText,
			"scope":              rootDiskLabel,
			"plan_sha256":        strings.Repeat("a", 64),
			"owner_installation": owner.Installation,
			"owner_network":      owner.Network,
			"owner_cluster_uid":  owner.ClusterUID,
			"owner_uid":          owner.OwnerUID,
			"owner_generation":   strconv.FormatInt(owner.Generation, 10),
		},
	}
	if _, err = setupManagement.CoreV1().ConfigMaps("default").Create(ctx, snapshot, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	if _, err = setupWorkload.CoreV1().ConfigMaps("default").Get(ctx, "sentinel", metav1.GetOptions{}); !apierrors.IsNotFound(
		err,
	) {
		t.Fatalf("sentinel exists or unreadable: %v", err)
	}

	var writes atomic.Int64

	monitored := func(cfg *rest.Config) *kubernetes.Clientset {
		t.Helper()

		copy := rest.CopyConfig(cfg)
		copy.WrapTransport = func(base http.RoundTripper) http.RoundTripper { return labReadTransport{base, &writes} }

		c, e := kubernetes.NewForConfig(copy)
		if e != nil {
			t.Fatal(e)
		}

		return c
	}
	adapter := &isolatedObservedAdapter{
		management:   monitored(managementConfig),
		workload:     monitored(workloadConfig),
		snapshotName: commandSnapshot,
	}

	observation, err := adapter.Observe(ctx, Restore)
	if err != nil {
		t.Fatal(err)
	}

	if err = ValidateRestore(owner, observation); err != nil {
		t.Fatalf("snapshot metadata rejected: %v", err)
	}

	if !observation.ManagementReady || !observation.WorkloadReady || observation.SentinelVerified {
		t.Fatalf("wrong observation: %+v", observation)
	}

	dir := t.TempDir()

	locks := filepath.Join(dir, "locks")
	if err = os.Mkdir(locks, 0o700); err != nil {
		t.Fatal(err)
	}

	executor := Executor{
		LeaseDir:     locks,
		JournalPath:  filepath.Join(dir, "journal.json"),
		PlanDigest:   strings.Repeat("a", 64),
		OperationKey: "isolated-restore",
		Owner:        owner,
		Adapter:      adapter,
	}
	if err = executor.Run(ctx, Restore); err == nil || !strings.Contains(err.Error(), "incomplete") {
		t.Fatalf("missing sentinel did not block recovery: %v", err)
	}

	if adapter.effects.Load() != 0 || writes.Load() != 0 {
		t.Fatal("incomplete restore produced effects or API writes")
	}

	t.Logf(
		"restored management snapshot metadata verified; sentinel absent; effects=%d HTTP writes=%d",
		adapter.effects.Load(),
		writes.Load(),
	)
}
