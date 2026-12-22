//go:build linux

package liveup

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/tools/clientcmd"
	clientconfig "k8s.io/client-go/tools/clientcmd/api"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/moeryomenko/k8labs/internal/kube"
)

const (
	ownerAnnotation     = "k8labs.io/installation"
	workloadClusterKind = "Cluster"
	resourceSetKind     = "ClusterResourceSet"
	addonResourceType   = "addons.cluster.x-k8s.io/resource-set"
)

func workloadKinds() map[string][]string {
	return map[string][]string{
		"cluster.x-k8s.io/v1beta2":                 {workloadClusterKind, "ClusterClass"},
		"infrastructure.cluster.x-k8s.io/v1alpha1": {"HypervisorClusterTemplate", "HypervisorMachineTemplate"},
		"controlplane.cluster.x-k8s.io/v1alpha1":   {"HypervisorControlPlaneTemplate"},
		"bootstrap.cluster.x-k8s.io/v1alpha1":      {"HypervisorConfigTemplate"},
		"addons.cluster.x-k8s.io/v1beta1":          {resourceSetKind},
		"addons.cluster.x-k8s.io/v1beta2":          {resourceSetKind},
		"v1":                                       {"Secret"},
	}
}

func (t *target) validateBundle() error {
	_, err := t.bundleObjects()
	return err
}

//nolint:gocyclo // Validate each document and the bundle-wide uniqueness contract in one pass.
func (t *target) bundleObjects() ([]unstructured.Unstructured, error) {
	reader := yaml.NewYAMLReader(bufio.NewReader(bytes.NewReader(t.bundle)))

	var objects []unstructured.Unstructured

	seen := map[string]bool{}
	found := false

	for {
		raw, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			return nil, err
		}

		if len(bytes.TrimSpace(raw)) == 0 {
			continue
		}

		encoded, err := yaml.ToJSON(raw)
		if err != nil {
			return nil, errors.New("invalid live workload bundle document")
		}

		var object unstructured.Unstructured
		if err = json.Unmarshal(encoded, &object); err != nil {
			if bytes.Equal(encoded, []byte("null")) {
				continue
			}

			return nil, errors.New("invalid live workload object")
		}

		key := object.GetAPIVersion() + "/" + object.GetKind() + "/" + object.GetName()
		if err := t.validateBundleObject(object); err != nil {
			return nil, err
		}

		if seen[key] {
			return nil, errors.New("duplicate live workload bundle object")
		}

		seen[key] = true

		if object.GetKind() == workloadClusterKind {
			if found || object.GetName() != t.workload {
				return nil, errors.New("bundle must contain exactly the selected Cluster")
			}

			found = true
		}

		objects = append(objects, object)
	}

	if !found {
		return nil, errors.New("workload bundle has no Cluster")
	}

	return objects, nil
}

func (t *target) validateBundleObject(object unstructured.Unstructured) error {
	if object.GetNamespace() != t.namespace || object.GetName() == "" || object.GetGenerateName() != "" {
		return errors.New("workload bundle must use explicit names in the selected namespace")
	}

	if !slices.Contains(workloadKinds()[object.GetAPIVersion()], object.GetKind()) {
		return fmt.Errorf("unsupported workload bundle object %s %s", object.GetAPIVersion(), object.GetKind())
	}

	if object.GetKind() == "Secret" {
		secretType, _, _ := unstructured.NestedString(object.Object, "type")
		if secretType != addonResourceType {
			return errors.New("workload bundle only accepts addon Secrets")
		}
	}

	if serverMetadata(object) {
		return errors.New("workload bundle contains server-managed metadata")
	}

	if _, exists := object.Object["status"]; exists {
		return errors.New("workload bundle contains status")
	}

	return nil
}

func serverMetadata(object unstructured.Unstructured) bool {
	return object.GetUID() != "" || object.GetResourceVersion() != "" ||
		len(object.GetOwnerReferences()) != 0 || len(object.GetFinalizers()) != 0
}

func (t *target) applyWorkload(ctx context.Context) error {
	if _, err := t.managementUID(ctx); err != nil {
		return err
	}

	current, err := t.currentWorkload(ctx)
	if err != nil {
		return err
	}

	if current != nil {
		return errors.New("workload already exists")
	}

	objects, err := t.bundleObjects()
	if err != nil {
		return err
	}

	sort.SliceStable(objects, func(i, j int) bool {
		return workloadOrder(objects[i].GetKind()) < workloadOrder(objects[j].GetKind())
	})

	for _, object := range objects {
		if err := t.createWorkloadObject(ctx, object); err != nil {
			return err
		}
	}

	return nil
}

func workloadOrder(kind string) int {
	switch kind {
	case workloadClusterKind:
		return 2
	case "ClusterClass", resourceSetKind:
		return 1
	default:
		return 0
	}
}

func (t *target) createWorkloadObject(ctx context.Context, object unstructured.Unstructured) error {
	if err := t.check(ctx); err != nil {
		return err
	}

	if _, err := t.managementUID(ctx); err != nil {
		return err
	}

	annotations := object.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}

	annotations[ownerAnnotation] = t.owner.Installation
	object.SetAnnotations(annotations)

	raw, err := json.Marshal(object.Object)
	if err != nil {
		return err
	}

	_, err = t.kubectl(ctx, raw, "create", "-f", "-")
	if err != nil {
		return fmt.Errorf("create %s %s: %w", object.GetKind(), object.GetName(), err)
	}

	return nil
}

func (t *target) currentWorkload(ctx context.Context) (*unstructured.Unstructured, error) {
	raw, err := t.kubectl(ctx, nil, "get", "clusters.cluster.x-k8s.io", "--all-namespaces", "-o", "json")
	if err != nil {
		return nil, err
	}

	var list unstructured.UnstructuredList
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}

	if len(list.Items) == 0 {
		return nil, nil
	}

	if len(list.Items) != 1 {
		return nil, errors.New("management plane contains more than one CAPH workload")
	}

	current := &list.Items[0]
	if current.GetNamespace() != t.namespace || current.GetName() != t.workload || current.GetUID() == "" ||
		current.GetAnnotations()[ownerAnnotation] != t.owner.Installation || current.GetDeletionTimestamp() != nil {
		return nil, errors.New("management plane contains an unowned or terminating workload")
	}

	return current, nil
}

func (t *target) observeWorkload(ctx context.Context) (kube.StageState, error) {
	current, err := t.currentWorkload(ctx)
	if err != nil {
		return kube.StageUnknown, err
	}

	if current == nil {
		return kube.StageMissing, nil
	}

	if !workloadAvailable(current) {
		return kube.StageWaiting, nil
	}

	ready, err := t.verifyWorkloadNodes(ctx, current)
	if !ready || err != nil {
		return kube.StageWaiting, err
	}

	return kube.StageReady, nil
}

func workloadAvailable(c *unstructured.Unstructured) bool {
	conditions, _, _ := unstructured.NestedSlice(c.Object, "status", "conditions")
	for _, raw := range conditions {
		condition, ok := raw.(map[string]any)
		if ok && condition["type"] == "Available" && condition["status"] == "True" {
			return true
		}
	}

	return false
}

func (t *target) workloadKubeconfig(ctx context.Context) ([]byte, error) {
	raw, err := t.kubectl(
		ctx,
		nil,
		"-n",
		t.namespace,
		"get",
		"secret",
		t.workload+"-kubeconfig",
		"--ignore-not-found",
		"-o",
		"json",
	)
	if err != nil || len(raw) == 0 {
		return nil, err
	}
	defer clear(raw)

	var secret corev1.Secret
	if json.Unmarshal(raw, &secret) != nil || secret.Labels["cluster.x-k8s.io/cluster-name"] != t.workload {
		return nil, errors.New("invalid workload kubeconfig Secret")
	}

	return secret.Data["value"], nil
}

func (t *target) verifyWorkloadNodes(ctx context.Context, c *unstructured.Unstructured) (bool, error) {
	data, err := t.workloadKubeconfig(ctx)
	if err != nil || len(data) == 0 {
		return false, err
	}
	defer clear(data)

	conf, err := workloadClient(data, c)
	if err != nil {
		return false, err
	}

	workload, err := t.bindWorkload(ctx, conf)
	if err != nil {
		return false, err
	}

	nodes, err := kube.ObserveNodes(ctx, workload)
	if err != nil || len(nodes) != t.nodes {
		return false, err
	}

	for _, node := range nodes {
		if !node.Ready {
			return false, nil
		}
	}

	if err := t.publishWorkload(c.GetUID(), workload.Identity.SystemNamespaceUID, data); err != nil {
		return false, err
	}

	return true, nil
}

func (t *target) bindWorkload(ctx context.Context, conf client.Client) (kube.Workload, error) {
	var ns corev1.Namespace
	if err := conf.Get(ctx, client.ObjectKey{Name: "kube-system"}, &ns); err != nil {
		return kube.Workload{}, err
	}

	management, err := t.managementUID(ctx)
	if err != nil {
		return kube.Workload{}, err
	}

	if ns.UID == "" || ns.UID == types.UID(management) {
		return kube.Workload{}, errors.New("workload identity overlaps management")
	}

	return kube.BindWorkload(ctx, conf, conf, kube.Identity{SystemNamespaceUID: ns.UID})
}

func workloadClient(raw []byte, owner *unstructured.Unstructured) (client.Client, error) {
	cfg, err := clientcmd.Load(raw)
	if err != nil {
		return nil, errors.New("invalid workload kubeconfig")
	}

	selected := cfg.Contexts[cfg.CurrentContext]
	if selected == nil {
		return nil, errors.New("missing workload kubeconfig context")
	}

	cluster, auth := cfg.Clusters[selected.Cluster], cfg.AuthInfos[selected.AuthInfo]
	if !embeddedTLS(cluster) || !embeddedClient(auth) {
		return nil, errors.New("workload kubeconfig requires embedded TLS credentials")
	}

	if err := validateWorkloadURL(cluster.Server, owner); err != nil {
		return nil, err
	}

	config, err := clientcmd.NewNonInteractiveClientConfig(*cfg, cfg.CurrentContext, &clientcmd.ConfigOverrides{}, nil).
		ClientConfig()
	if err != nil {
		return nil, err
	}

	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		return nil, err
	}

	return client.New(config, client.Options{Scheme: scheme})
}

func embeddedTLS(cluster *clientconfig.Cluster) bool {
	return cluster != nil && !cluster.InsecureSkipTLSVerify && cluster.ProxyURL == "" &&
		cluster.CertificateAuthority == "" && len(cluster.CertificateAuthorityData) != 0
}

func embeddedClient(auth *clientconfig.AuthInfo) bool {
	return auth != nil && auth.Exec == nil && auth.AuthProvider == nil &&
		auth.TokenFile == "" && auth.ClientKey == "" && auth.ClientCertificate == ""
}

func validateWorkloadURL(server string, owner *unstructured.Unstructured) error {
	host, _, _ := unstructured.NestedString(owner.Object, "spec", "controlPlaneEndpoint", "host")
	port, _, _ := unstructured.NestedInt64(owner.Object, "spec", "controlPlaneEndpoint", "port")

	want := (&url.URL{Scheme: "https", Host: net.JoinHostPort(host, strconv.FormatInt(port, 10))}).String()
	if host != "host.containers.internal" || port < 1 || port > 65535 || server != want {
		return errors.New("workload kubeconfig endpoint differs from the observed Cluster")
	}

	return nil
}

func (t *target) publishWorkload(cluster, system types.UID, data []byte) error {
	identity := []byte(string(cluster) + "\n" + string(system) + "\n")
	for _, item := range []struct {
		name string
		data []byte
	}{{"workload.uid", identity}, {"workload.kubeconfig", data}} {
		path := filepath.Join(t.root, item.name)

		old, err := readBounded(path, 1<<20, true)
		if errors.Is(err, os.ErrNotExist) {
			if err := writeOnce(path, item.data); err != nil {
				return err
			}

			continue
		}

		if err != nil {
			return err
		}

		equal := bytes.Equal(old, item.data)
		clear(old)

		if !equal {
			return errors.New("published workload identity or credentials changed")
		}
	}

	return nil
}
