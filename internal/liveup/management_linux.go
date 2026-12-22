//go:build linux

package liveup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/moeryomenko/k8labs/internal/agent"
	"github.com/moeryomenko/k8labs/internal/bootstrap"
	"github.com/moeryomenko/k8labs/internal/kube"
	"github.com/moeryomenko/k8labs/internal/lockfile"
)

func (t *target) verifyProviderInputs() error {
	raw, err := lockfile.Canonical(t.lock)
	if err != nil {
		return err
	}

	type artifact struct {
		ID  string
		SHA string `json:"sha256"`
	}

	var value struct {
		Cert struct {
			Manifest struct {
				SHA string `json:"sha256"`
			}
		} `json:"cert_manager"`
		Artifacts []artifact
	}
	if err := json.Unmarshal(raw, &value); err != nil {
		return err
	}

	digest := func(data []byte) string { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }
	if digest(t.cert) != value.Cert.Manifest.SHA {
		return errors.New("cert-manager manifest digest mismatch")
	}

	coreDigest := digest(t.core)
	core := slices.ContainsFunc(value.Artifacts, func(a artifact) bool {
		return strings.HasPrefix(a.ID, "cluster-api-") && strings.HasSuffix(a.ID, "-core-components") && coreDigest == a.SHA
	})

	if !core {
		return errors.New("cluster API core manifest digest mismatch")
	}

	archive, err := readBounded(filepath.Join(t.root, "caph.tar.gz"), 32<<20, true)
	if err != nil {
		return err
	}

	if digest(archive) != t.providerSHA {
		return errors.New("CAPH source archive digest mismatch")
	}

	return nil
}

func (t *target) kubectl(ctx context.Context, input []byte, args ...string) ([]byte, error) {
	return t.runner.Run(ctx, append([]string{"--context", t.contextName, "--request-timeout=12s"}, args...), input)
}

func (t *target) kindExists(ctx context.Context) (bool, error) {
	raw, err := t.run(ctx, t.kind, "get", "clusters")
	return slices.Contains(strings.Fields(string(raw)), t.name), err
}

func (t *target) ensureKind(ctx context.Context) error {
	if err := t.createKind(ctx); err != nil {
		return err
	}

	uid, err := t.apiUID(ctx)
	if err != nil {
		return err
	}

	return writeOnce(filepath.Join(t.root, "management.uid"), []byte(uid))
}

func (t *target) createKind(ctx context.Context) error {
	exists, err := t.kindExists(ctx)
	if err != nil {
		return err
	}

	if exists {
		return errors.New("refusing to adopt an existing Kind cluster")
	}

	if _, err = os.Lstat(t.kubeconfig); !errors.Is(err, os.ErrNotExist) {
		return errors.New("management kubeconfig already exists")
	}

	if err := t.check(ctx); err != nil {
		return err
	}

	settings, err := t.kindSettings()
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(settings) }()

	_, err = t.run(
		ctx,
		t.kind,
		"create",
		"cluster",
		"--name",
		t.name,
		"--image",
		t.kindImage,
		"--config",
		settings,
		"--kubeconfig",
		t.kubeconfig,
		"--wait",
		"5m",
	)
	if err != nil {
		return err
	}

	return os.Chmod(t.kubeconfig, 0o600)
}

func (t *target) kindSettings() (string, error) {
	file, err := os.CreateTemp(t.root, ".kind-*.yaml")
	if err != nil {
		return "", err
	}

	// Native snapshots also work inside the rootless Podman lab capsule.
	_, err = file.WriteString(`kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
containerdConfigPatches:
- |-
  [plugins."io.containerd.grpc.v1.cri".containerd]
    snapshotter = "native"
`)
	if err := errors.Join(err, file.Close()); err != nil {
		_ = os.Remove(file.Name())
		return "", err
	}

	return file.Name(), nil
}

func (t *target) apiUID(ctx context.Context) (string, error) {
	if _, err := readBounded(t.kubeconfig, 1<<20, true); err != nil {
		return "", err
	}

	raw, err := t.kubectl(ctx, nil, "get", "namespace", "kube-system", "-o", "jsonpath={.metadata.uid}")
	if err != nil {
		return "", err
	}

	uid := strings.TrimSpace(string(raw))
	if uid == "" {
		return "", errors.New("management namespace UID unavailable")
	}

	return uid, nil
}

func (t *target) managementUID(ctx context.Context) (string, error) {
	expected, err := readBounded(filepath.Join(t.root, "management.uid"), 128, true)
	if err != nil {
		return "", fmt.Errorf("read owned management identity: %w", err)
	}

	uid, err := t.apiUID(ctx)
	if err != nil {
		return "", err
	}

	if uid != string(expected) {
		return "", errors.New("management API identity changed")
	}

	return uid, nil
}

func (t *target) deployment(ctx context.Context, ns, name string) (kube.StageState, error) {
	raw, err := t.kubectl(ctx, nil, "-n", ns, "get", "deployment", name, "--ignore-not-found", "-o", "json")
	if err != nil {
		return kube.StageUnknown, err
	}

	if len(raw) == 0 {
		return kube.StageMissing, nil
	}

	var obj struct {
		Metadata struct{ Generation int64 }
		Status   struct {
			ObservedGeneration int64
			Conditions         []struct{ Type, Status string }
		}
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return kube.StageUnknown, err
	}

	if obj.Metadata.Generation > 0 && obj.Status.ObservedGeneration >= obj.Metadata.Generation {
		for _, c := range obj.Status.Conditions {
			if c.Type == "Available" && c.Status == "True" {
				return kube.StageReady, nil
			}
		}
	}

	return kube.StageWaiting, nil
}

func (t *target) observe(ctx context.Context) (kube.BootstrapFacts, error) {
	facts := kube.BootstrapFacts{
		Kind:        kube.StageMissing,
		API:         kube.StageMissing,
		CertManager: kube.StageMissing,
		CAPI:        kube.StageMissing,
		CAPH:        kube.StageMissing,
		Webhooks:    kube.StageMissing,
		Workload:    kube.StageMissing,
	}

	exists, err := t.kindExists(ctx)
	if err != nil || !exists {
		return facts, err
	}

	if _, err = t.managementUID(ctx); err != nil {
		return facts, err
	}

	facts.Kind, facts.API = kube.StageReady, kube.StageReady
	if facts.CertManager, err = t.deployment(ctx, "cert-manager", "cert-manager-webhook"); err != nil {
		return facts, err
	}

	if facts.CAPI, err = t.deployment(ctx, "capi-system", "capi-controller-manager"); err != nil {
		return facts, err
	}

	if facts.CAPH, err = t.deployment(ctx, "hypervisor-system", "controller-manager"); err != nil {
		return facts, err
	}

	if facts.CAPH == kube.StageReady {
		facts.Webhooks, err = t.observeWebhooks(ctx)
		if err != nil || facts.Webhooks != kube.StageReady {
			return facts, err
		}

		facts.Workload, err = t.observeWorkload(ctx)
	}

	return facts, err
}

func (t *target) observeWebhooks(ctx context.Context) (kube.StageState, error) {
	raw, err := t.kubectl(
		ctx,
		nil,
		"-n",
		"hypervisor-system",
		"get",
		"endpointslices",
		"-l",
		"kubernetes.io/service-name=webhook-service",
		"-o",
		"json",
	)
	if err != nil {
		return kube.StageUnknown, err
	}

	var list struct {
		Items []struct {
			Endpoints []struct{ Conditions struct{ Ready *bool } }
		}
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return kube.StageUnknown, err
	}

	for _, slice := range list.Items {
		for _, endpoint := range slice.Endpoints {
			if endpoint.Conditions.Ready != nil && *endpoint.Conditions.Ready {
				return kube.StageReady, nil
			}
		}
	}

	return kube.StageWaiting, nil
}

func (t *target) installCertManager(ctx context.Context) error {
	if _, err := t.managementUID(ctx); err != nil {
		return err
	}

	if _, err := t.kubectl(ctx, t.cert, "apply", "--server-side", "-f", "-"); err != nil {
		return err
	}

	_, err := t.kubectl(
		ctx,
		nil,
		"-n",
		"cert-manager",
		"wait",
		"--for=condition=Available",
		"deployment",
		"--all",
		"--timeout=5m",
	)

	return err
}

func (t *target) installCAPI(ctx context.Context) error {
	if _, err := t.managementUID(ctx); err != nil {
		return err
	}

	core, err := bootstrap.CoreComponents(t.core)
	if err != nil {
		return err
	}

	if _, err = t.kubectl(ctx, core, "apply", "--server-side", "-f", "-"); err != nil {
		return err
	}

	_, err = t.kubectl(
		ctx,
		nil,
		"-n",
		"capi-system",
		"wait",
		"--for=condition=Available",
		"deployment/capi-controller-manager",
		"--timeout=5m",
	)

	return err
}

type managementGuard struct{ t *target }

func (g managementGuard) Check(ctx context.Context, name string) error {
	if name != g.t.contextName {
		return errors.New("management context mismatch")
	}

	if err := g.t.check(ctx); err != nil {
		return err
	}

	_, err := g.t.managementUID(ctx)

	return err
}

func (t *target) agentMaterial(ctx context.Context) (bootstrap.Material, error) {
	material := bootstrap.Material{ServerName: agent.HostAgentServerName, ManagerIdentity: agent.ManagerIdentity}

	address, err := readBounded(filepath.Join(t.root, "agent-address"), 128, true)
	if err != nil {
		return material, err
	}

	material.Address = strings.TrimSpace(string(address))
	for name, dst := range map[string]*[]byte{"ca.crt": &material.CA, "manager.crt": &material.ManagerCert, "manager.key": &material.ManagerKey, "id_ed25519.pub": &material.SSHPublicKey} {
		*dst, err = readBounded(filepath.Join(t.root, name), 65536, true)
		if err != nil {
			clear(material.ManagerKey)
			return material, err
		}
	}

	config, err := agent.ClientTLS(material.CA, material.ManagerCert, material.ManagerKey, material.ServerName)
	if err == nil {
		_, err = agent.Health(ctx, net.JoinHostPort(material.Address, "9444"), config)
	}

	if err != nil {
		clear(material.ManagerKey)
	}

	return material, err
}

func (t *target) installCAPH(ctx context.Context) error {
	material, err := t.agentMaterial(ctx)
	if err != nil {
		return err
	}
	defer clear(material.ManagerKey)

	host, corefile, err := t.providerNetworkInputs(ctx)
	if err != nil {
		return err
	}

	dir, err := os.MkdirTemp(t.root, ".provider-")
	if err != nil {
		return err
	}

	defer func() { _ = os.RemoveAll(dir) }()

	plan, err := t.prepareCAPH(ctx, dir, material, corefile, host)
	if err != nil {
		return err
	}

	defer func() {
		for _, raw := range plan.Secrets {
			clear(raw)
		}
	}()

	backend, err := bootstrap.NewKubectlBackend(ctx, t.contextName, t.cert, t.lock, plan, t.runner, managementGuard{t})
	if err != nil {
		return err
	}
	defer backend.Close()

	return applyProvider(ctx, backend, plan)
}

func (t *target) providerNetworkInputs(ctx context.Context) (host, corefile string, err error) {
	if _, err := t.managementUID(ctx); err != nil {
		return "", "", err
	}

	hosts, err := t.run(ctx, t.podman, "exec", t.name+"-control-plane", "cat", "/etc/hosts")
	if err != nil {
		return "", "", err
	}

	host, err = bootstrap.ParseHostEndpoint(string(hosts))
	if err != nil {
		return "", "", err
	}

	core, err := t.kubectl(ctx, nil, "-n", "kube-system", "get", "configmap", "coredns", "-o", "jsonpath={.data.Corefile}")

	return host, string(core), err
}

func applyProvider(ctx context.Context, backend *bootstrap.KubectlBackend, plan bootstrap.Prepared) error {
	if err := backend.DNS(ctx, plan.Corefile); err != nil {
		return err
	}

	if err := backend.Credentials(ctx, plan.Secrets); err != nil {
		return err
	}

	if err := backend.Provider(ctx, plan.ReleaseTree); err != nil {
		return err
	}

	if err := backend.Policy(ctx, plan.NetworkPolicy); err != nil {
		return err
	}

	return backend.WaitManagement(ctx)
}

func (t *target) prepareCAPH(
	ctx context.Context,
	dir string,
	material bootstrap.Material,
	corefile, host string,
) (bootstrap.Prepared, error) {
	archive := filepath.Join(t.root, "caph.tar.gz")

	original, rendered := filepath.Join(dir, "original"), filepath.Join(dir, "rendered")
	for _, path := range []string{original, rendered} {
		if err := os.Mkdir(path, 0o700); err != nil {
			return bootstrap.Prepared{}, err
		}
	}

	source, err := bootstrap.Extract(ctx, archive, original, t.providerSHA)
	if err != nil {
		return bootstrap.Prepared{}, err
	}

	inputs := bootstrap.Inputs{
		CoreComponents: t.core,
		Corefile:       corefile,
		HostEndpoint:   host,
		ProviderImage:  t.providerImage,
		Material:       material,
	}
	for path, dst := range map[string]*[]byte{"config/manager/deployment.yaml": &inputs.ProviderDeployment, "config/webhook/manifests.yaml": &inputs.ProviderWebhooks, "config/release/kustomization.yaml": &inputs.ProviderRelease} {
		*dst, err = readBounded(filepath.Join(source, path), 8<<20, false)
		if err != nil {
			return bootstrap.Prepared{}, err
		}
	}

	plan, err := bootstrap.Prepare(inputs)
	if err != nil {
		return plan, err
	}

	tree, err := bootstrap.MaterializeRelease(
		ctx,
		archive,
		rendered,
		t.providerSHA,
		t.providerImage,
		material.Address,
		material.ServerName,
	)
	if err != nil {
		return bootstrap.Prepared{}, err
	}

	return bootstrap.BindReleaseTree(ctx, plan, tree)
}
