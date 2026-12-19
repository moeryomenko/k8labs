package kube

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	admissionv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	crclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"github.com/moeryomenko/k8labs/internal/ownership"
)

// This opt-in test starts two disposable control planes. It never uses the
// default kubeconfig or an existing cluster.
func TestDisposableControlPlanes(t *testing.T) {
	if os.Getenv("K8LABS_ENVTEST") != "1" {
		t.Skip("set K8LABS_ENVTEST=1 with K8LABS_ENVTEST_ASSETS to run")
	}

	assets := os.Getenv("K8LABS_ENVTEST_ASSETS")
	if !filepath.IsAbs(assets) {
		t.Fatal("absolute K8LABS_ENVTEST_ASSETS required")
	}

	for _, name := range []string{"etcd", "kube-apiserver"} {
		if _, err := os.Stat(filepath.Join(assets, name)); err != nil {
			t.Fatal(err)
		}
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
			if err := e.Stop(); err != nil {
				t.Errorf("stop envtest: %v", err)
			}
		})

		c, err := kubernetes.NewForConfig(cfg)
		if err != nil {
			t.Fatal(err)
		}

		return cfg, c
	}
	managementConfig, management := start()
	workloadConfig, workload := start()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	makeBinding := func(cfg *rest.Config, c *kubernetes.Clientset, name string) (string, Identity) {
		t.Helper()

		ns, err := c.CoreV1().Namespaces().Get(ctx, kubeSystemNamespace, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			ns, err = c.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{Name: kubeSystemNamespace}, metav1.CreateOptions{})
		}

		if err != nil {
			t.Fatal(err)
		}

		raw := clientcmdapi.NewConfig()
		raw.Clusters[modeLocal] = &clientcmdapi.Cluster{Server: cfg.Host, CertificateAuthorityData: cfg.CAData}
		raw.AuthInfos[modeLocal] = &clientcmdapi.AuthInfo{
			ClientCertificateData: cfg.CertData,
			ClientKeyData:         cfg.KeyData,
			Token:                 cfg.BearerToken,
			Username:              cfg.Username,
			Password:              cfg.Password,
		}
		raw.Contexts[modeLocal] = &clientcmdapi.Context{Cluster: modeLocal, AuthInfo: modeLocal}
		raw.CurrentContext = modeLocal

		data, err := clientcmd.Write(*raw)
		if err != nil {
			t.Fatal(err)
		}

		path := filepath.Join(t.TempDir(), name)
		if err = os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}

		return path, Identity{SystemNamespaceUID: ns.UID}
	}
	managementPath, managementID := makeBinding(managementConfig, management, "management")
	workloadPath, workloadID := makeBinding(workloadConfig, workload, "workload")

	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	boundManagement, err := OpenManagement(ctx, managementPath, modeLocal, scheme, managementID)
	if err != nil {
		t.Fatal(err)
	}

	boundWorkload, err := OpenWorkload(ctx, workloadPath, modeLocal, scheme, workloadID)
	if err != nil {
		t.Fatal(err)
	}

	if err = Distinct(boundManagement, boundWorkload); err != nil {
		t.Fatal(err)
	}

	if ok, err := DiscoveryReady(management.Discovery(), []RequiredResource{{Resource: schema.GroupVersionResource{Version: "v1", Resource: configmapsLabel}, Verbs: []string{commandGet, "patch"}}}); err != nil ||
		!ok {
		t.Fatalf("production discovery: %v %v", ok, err)
	}

	resources, err := management.Discovery().ServerResourcesForGroupVersion("v1")
	if err != nil {
		t.Fatal(err)
	}

	found := false

	for _, r := range resources.APIResources {
		if r.Name == configmapsLabel {
			found = true
		}
	}

	if !found {
		t.Fatal("configmaps missing from discovery")
	}

	watch, err := management.CoreV1().
		ConfigMaps(defaultLabel).
		Watch(ctx, metav1.ListOptions{LabelSelector: "k8labs-test=watch"})
	if err != nil {
		t.Fatal(err)
	}
	defer watch.Stop()

	cm := &corev1.ConfigMap{
		Name:      "observed",
		Namespace: defaultLabel,
		Labels:    map[string]string{"k8labs-test": "watch"},
		Data:      map[string]string{"value": "one"},
	}

	created, err := management.CoreV1().ConfigMaps(defaultLabel).Create(ctx, cm, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}

	select {
	case event, ok := <-watch.ResultChan():
		if !ok {
			t.Fatal("watch closed")
		}

		seen, ok := event.Object.(*corev1.ConfigMap)
		if !ok || seen.UID != created.UID {
			t.Fatalf("unexpected watch event %v", event)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	if _, err = workload.CoreV1().ConfigMaps(defaultLabel).Get(ctx, "observed", metav1.GetOptions{}); !apierrors.IsNotFound(
		err,
	) {
		t.Fatalf("management object leaked to workload: %v", err)
	}

	apply := func(manager, value string) error {
		body := []byte(
			fmt.Sprintf(
				`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"applied","namespace":"default"},"data":{"value":%q}}`,
				value,
			),
		)
		_, e := management.CoreV1().
			ConfigMaps(defaultLabel).
			Patch(ctx, "applied", types.ApplyPatchType, body, metav1.PatchOptions{FieldManager: manager})

		return e
	}
	if err = apply("first", "one"); err != nil {
		t.Fatal(err)
	}

	if err = apply("second", "two"); !apierrors.IsConflict(err) {
		t.Fatalf("expected apply conflict, got %v", err)
	}

	// Exercise the production guarded writer on an existing, owned object.
	initial := []byte(
		`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"guarded","namespace":"default","labels":{"owner":"lab"}},"data":{"value":"old"}}`,
	)

	target, err := management.CoreV1().
		ConfigMaps(defaultLabel).
		Patch(ctx, "guarded", types.ApplyPatchType, initial, metav1.PatchOptions{FieldManager: "k8labs"})
	if err != nil {
		t.Fatal(err)
	}

	owner := ownership.Identity{
		Installation: labLabel,
		Network:      "n",
		ClusterUID:   commandCluster,
		OwnerUID:     "node",
		Generation:   1,
	}
	desired := &corev1.ConfigMap{
		APIVersion: "v1",
		Kind:       "ConfigMap",
		Name:       "guarded",
		Namespace:  defaultLabel,
		Labels:     map[string]string{"owner": labLabel},
		Data:       map[string]string{"value": "new"},
	}

	req := ApplyRequest{
		Key:              "apply",
		FieldManager:     "k8labs",
		Desired:          desired,
		TargetUID:        target.UID,
		TargetGeneration: target.Generation,
		Owner:            owner,
		Journal:          ownership.Store{Path: filepath.Join(t.TempDir(), "journal")},
		VerifyOwner: func(_ context.Context, obj crclient.Object) (ownership.Identity, error) {
			if obj.GetLabels()["owner"] != labLabel {
				return ownership.Identity{}, fmt.Errorf("foreign owner")
			}

			return owner, nil
		},
		ValidateDesired: func(_ crclient.Object, d crclient.Object) error {
			if d.GetLabels()["owner"] != labLabel {
				return fmt.Errorf("owner mutation")
			}

			return nil
		},
		JournalProjection: func(obj crclient.Object) (json.RawMessage, error) {
			return json.Marshal(struct {
				Value string `json:"value"`
			}{obj.(*corev1.ConfigMap).Data["value"]})
		},
		Satisfied: func(obj crclient.Object) bool { return obj.(*corev1.ConfigMap).Data["value"] == "new" },
	}
	if err = boundManagement.ApplyExisting(ctx, req); err != nil {
		t.Fatal(err)
	}

	records, dirty, err := req.Journal.Read()
	if err != nil || dirty || len(records) != 1 || records[0].State != ownership.Verified {
		t.Fatalf("apply journal=%v dirty=%v err=%v", records, dirty, err)
	}

	req.Key = "conflict"
	req.FieldManager = "other-manager"
	req.Journal = ownership.Store{Path: filepath.Join(t.TempDir(), "journal")}
	desired.Data["value"] = otherLabel

	req.Satisfied = func(obj crclient.Object) bool { return obj.(*corev1.ConfigMap).Data["value"] == otherLabel }
	if err = boundManagement.ApplyExisting(ctx, req); !apierrors.IsConflict(err) {
		t.Fatalf("expected guarded apply conflict: %v", err)
	}

	policy := &admissionv1.ValidatingAdmissionPolicy{
		Name: "deny-blocked.k8labs.test",
		Spec: admissionv1.ValidatingAdmissionPolicySpec{
			MatchConstraints: &admissionv1.MatchResources{
				ResourceRules: []admissionv1.NamedRuleWithOperations{
					{
						Operations:  []admissionv1.OperationType{admissionv1.Create},
						APIGroups:   []string{""},
						APIVersions: []string{"v1"},
						Resources:   []string{configmapsLabel},
					},
				},
			},
			Validations: []admissionv1.Validation{
				{Expression: "object.metadata.name != \u0027blocked\u0027", Message: "blocked by test policy"},
			},
		},
	}
	if _, err = management.AdmissionregistrationV1().ValidatingAdmissionPolicies().Create(ctx, policy, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	binding := &admissionv1.ValidatingAdmissionPolicyBinding{
		Name: "deny-blocked.k8labs.test",
		Spec: admissionv1.ValidatingAdmissionPolicyBindingSpec{
			PolicyName:        policy.Name,
			ValidationActions: []admissionv1.ValidationAction{admissionv1.Deny},
		},
	}
	if _, err = management.AdmissionregistrationV1().ValidatingAdmissionPolicyBindings().Create(ctx, binding, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	for {
		_, err = management.CoreV1().
			ConfigMaps(defaultLabel).
			Create(ctx, &corev1.ConfigMap{Name: "blocked", Namespace: defaultLabel}, metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}})
		if err != nil && (apierrors.IsForbidden(err) || apierrors.IsInvalid(err)) &&
			strings.Contains(err.Error(), "deny-blocked.k8labs.test") &&
			strings.Contains(err.Error(), "blocked by test policy") {
			break
		}

		if err != nil {
			t.Fatalf("unexpected admission result: %v reason=%s", err, apierrors.ReasonForError(err))
		}

		select {
		case <-ctx.Done():
			t.Fatal("admission policy did not enforce")
		case <-time.After(100 * time.Millisecond):
		}
	}
}
