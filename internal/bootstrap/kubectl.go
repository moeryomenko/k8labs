package bootstrap

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/moeryomenko/k8labs/internal/lockfile"
)

// CommandRunner is injected by a qualified caller. Implementations must honor
// cancellation, bound captured output, and not log stdin, which may contain
// private credentials.
type CommandRunner interface {
	Run(context.Context, []string, []byte) ([]byte, error)
}

// TargetGuard must verify the exact target identity and held ownership fence.
type TargetGuard interface {
	Check(context.Context, string) error
}

// KubectlBackend translates the bootstrap workflow into explicit kubectl
// invocations. It has no default runner or guard and is not registered for
// production dispatch.
type KubectlBackend struct {
	contextName                               string
	certManager                               []byte
	certDigest                                string
	coreDigest, providerDigest, providerImage string
	approved                                  Prepared
	closed                                    bool
	runner                                    CommandRunner
	guard                                     TargetGuard
}

var kubeContext = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

func NewKubectlBackend(
	ctx context.Context,
	contextName string,
	certManager, lock []byte,
	plan Prepared,
	runner CommandRunner,
	guard TargetGuard,
) (*KubectlBackend, error) {
	if !kubeContext.MatchString(contextName) || runner == nil || guard == nil || len(certManager) == 0 ||
		len(certManager) > 32<<20 {
		return nil, errors.New("explicit target, bounded cert-manager input, runner and guard required")
	}

	pins, err := lockedBootstrapPins(lock)
	if err != nil {
		return nil, err
	}

	hash := sha256.Sum256(certManager)
	if hex.EncodeToString(hash[:]) != pins.cert {
		return nil, errors.New("cert-manager digest mismatch")
	}

	if invalidPreparedPlan(plan, pins) {
		return nil, errors.New("bootstrap plan differs from lock or was changed")
	}

	if _, err := BindReleaseTree(ctx, plan, plan.ReleaseTree); err != nil {
		return nil, err
	}

	return &KubectlBackend{
		contextName:    contextName,
		certManager:    bytes.Clone(certManager),
		certDigest:     pins.cert,
		coreDigest:     pins.core,
		providerDigest: pins.provider,
		providerImage:  pins.image,
		approved:       clonePrepared(plan),
		runner:         runner,
		guard:          guard,
	}, nil
}

func invalidPreparedPlan(plan Prepared, pins bootstrapPins) bool {
	return plan.fingerprint == "" || preparedFingerprint(plan) != plan.fingerprint || plan.coreSourceDigest != pins.core ||
		plan.ReleaseTree.sourceDigest != pins.provider ||
		plan.providerImage != pins.image
}

func clonePrepared(plan Prepared) Prepared {
	plan.CoreComponents = bytes.Clone(plan.CoreComponents)
	plan.ProviderDeployment = bytes.Clone(plan.ProviderDeployment)
	plan.ProviderWebhooks = bytes.Clone(plan.ProviderWebhooks)
	plan.ProviderRelease = bytes.Clone(plan.ProviderRelease)
	plan.NetworkPolicy = bytes.Clone(plan.NetworkPolicy)

	secrets := make([][]byte, len(plan.Secrets))
	for i, secret := range plan.Secrets {
		secrets[i] = bytes.Clone(secret)
	}

	plan.Secrets = secrets

	return plan
}

// Close clears the backend's credential copies; it must not run concurrently
// with a workflow operation.
func (b *KubectlBackend) Close() {
	for _, secret := range b.approved.Secrets {
		clear(secret)
	}

	b.closed = true
}

type bootstrapPins struct{ cert, core, provider, image string }

type bootstrapLock struct {
	CertManager struct {
		Version  string `json:"version"`
		Manifest struct {
			SHA string `json:"sha256"`
		} `json:"manifest"`
	} `json:"cert_manager"`
	ClusterAPI struct {
		Version string `json:"version"`
	} `json:"cluster_api"`
	Provider struct {
		Version string `json:"version"`
		Source  struct {
			SHA string `json:"sha256"`
		} `json:"source"`
		Image struct {
			Reference string `json:"reference"`
		} `json:"image"`
	} `json:"cluster_api_hypervisor"`
	Artifacts []struct {
		ID  string `json:"id"`
		SHA string `json:"sha256"`
	} `json:"artifacts"`
	Images []struct {
		ID        string `json:"id"`
		Reference string `json:"reference"`
	} `json:"oci_images"`
}

func lockedBootstrapPins(raw []byte) (bootstrapPins, error) {
	if err := lockfile.Validate(raw); err != nil {
		return bootstrapPins{}, err
	}

	canonical, err := lockfile.Canonical(raw)
	if err != nil {
		return bootstrapPins{}, err
	}

	var lock bootstrapLock
	if err := json.Unmarshal(canonical, &lock); err != nil {
		return bootstrapPins{}, err
	}

	pins := collectArtifactPins(lock)

	image, err := collectProviderImage(lock.Images)
	if err != nil {
		return bootstrapPins{}, err
	}

	pins.image = image
	if !bootstrapPinsAgree(pins, lock) {
		return bootstrapPins{}, errors.New("bootstrap lock entries do not agree")
	}

	return pins, nil
}

func collectArtifactPins(lock bootstrapLock) bootstrapPins {
	pins := bootstrapPins{}

	for _, artifact := range lock.Artifacts {
		switch artifact.ID {
		case "cert-manager-" + lock.CertManager.Version + "-manifest":
			pins.cert = artifact.SHA
		case "cluster-api-" + lock.ClusterAPI.Version + "-core-components":
			pins.core = artifact.SHA
		case "cluster-api-hypervisor-" + lock.Provider.Version + "-source":
			pins.provider = artifact.SHA
		}
	}

	return pins
}

func collectProviderImage(images []struct {
	ID        string `json:"id"`
	Reference string `json:"reference"`
},
) (string, error) {
	image := ""

	for _, item := range images {
		if item.ID == "cluster-api-hypervisor" {
			if image != "" {
				return "", errors.New("duplicate provider image")
			}

			image = item.Reference
		}
	}

	return image, nil
}

func bootstrapPinsAgree(pins bootstrapPins, lock bootstrapLock) bool {
	return pins.cert != "" && pins.cert == lock.CertManager.Manifest.SHA &&
		pins.core != "" && pins.provider != "" &&
		pins.provider == lock.Provider.Source.SHA &&
		pins.image != "" && pins.image == lock.Provider.Image.Reference
}

func (b *KubectlBackend) Check(ctx context.Context, plan Prepared) error {
	if plan.fingerprint == "" || preparedFingerprint(plan) != plan.fingerprint ||
		plan.fingerprint != b.approved.fingerprint ||
		plan.ReleaseTree != b.approved.ReleaseTree ||
		plan.coreSourceDigest != b.coreDigest ||
		plan.ReleaseTree.sourceDigest != b.providerDigest ||
		plan.providerImage != b.providerImage {
		return errors.New("bootstrap inputs differ from lock")
	}

	return b.checkTarget(ctx)
}

func (b *KubectlBackend) checkTarget(ctx context.Context) error {
	if b.closed {
		return errors.New("bootstrap backend is closed")
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	hash := sha256.Sum256(b.certManager)
	if hex.EncodeToString(hash[:]) != b.certDigest {
		return errors.New("cert-manager input changed")
	}

	return b.guard.Check(ctx, b.contextName)
}

func (b *KubectlBackend) command(ctx context.Context, input []byte, args ...string) ([]byte, error) {
	if err := b.checkTarget(ctx); err != nil {
		return nil, err
	}

	return b.runner.Run(ctx, append([]string{"--context", b.contextName}, args...), input)
}

func (b *KubectlBackend) DNS(ctx context.Context, desired string) error {
	if desired != b.approved.Corefile {
		return errors.New("CoreDNS input differs from approved plan")
	}

	raw, err := b.command(ctx, nil, "-n", "kube-system", "get", "configmap", "coredns", "-o", "json")
	if err != nil {
		return err
	}

	var current struct {
		Metadata struct {
			UID             string `json:"uid"`
			ResourceVersion string `json:"resourceVersion"`
		} `json:"metadata"`
		Data struct {
			Corefile string `json:"Corefile"`
		} `json:"data"`
	}
	if len(raw) > 1<<20 || json.Unmarshal(raw, &current) != nil || current.Data.Corefile == "" ||
		current.Metadata.UID == "" ||
		current.Metadata.ResourceVersion == "" {
		return errors.New("invalid CoreDNS observation")
	}

	if current.Data.Corefile == desired {
		return nil
	}

	patch, err := json.Marshal(
		[]map[string]any{
			{"op": testOperation, pathKey: "/metadata/uid", valueKey: current.Metadata.UID},
			{"op": testOperation, pathKey: "/metadata/resourceVersion", valueKey: current.Metadata.ResourceVersion},
			{"op": testOperation, pathKey: "/data/Corefile", valueKey: current.Data.Corefile},
			{"op": "replace", pathKey: "/data/Corefile", valueKey: desired},
		},
	)
	if err != nil {
		return err
	}

	_, err = b.command(
		ctx,
		nil,
		"-n",
		"kube-system",
		"patch",
		"configmap",
		"coredns",
		"--type=json",
		"--patch",
		string(patch),
	)

	return err
}

func (b *KubectlBackend) CertManager(ctx context.Context) error {
	_, err := b.command(ctx, b.certManager, "apply", "--server-side", "--force-conflicts", "-f", "-")
	return err
}

func (b *KubectlBackend) WaitCertManager(ctx context.Context) error {
	_, err := b.command(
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

func (b *KubectlBackend) Core(ctx context.Context, raw []byte) error {
	if !bytes.Equal(raw, b.approved.CoreComponents) {
		return errors.New("core input differs from approved plan")
	}

	_, err := b.command(ctx, raw, "apply", "--server-side", "--force-conflicts", "-f", "-")

	return err
}

func (b *KubectlBackend) Credentials(ctx context.Context, objects [][]byte) error {
	if len(objects) != 4 || len(objects) != len(b.approved.Secrets) {
		return errors.New("expected four credential objects")
	}

	for i, object := range objects {
		if !bytes.Equal(object, b.approved.Secrets[i]) {
			return errors.New("credential input differs from approved plan")
		}
	}

	for _, object := range objects {
		if _, err := b.command(ctx, object, "apply", "--server-side", "-f", "-"); err != nil {
			return err
		}
	}

	return nil
}

func (b *KubectlBackend) Provider(ctx context.Context, tree ReleaseTree) error {
	if tree != b.approved.ReleaseTree || !filepath.IsAbs(tree.Kustomization) ||
		filepath.Clean(tree.Kustomization) != tree.Kustomization ||
		tree.Kustomization != filepath.Join(tree.Root, "config", "release") ||
		tree.fingerprint == "" ||
		tree.sourceDigest != b.providerDigest {
		return errors.New("invalid provider release tree")
	}

	return verifyProviderTree(b, ctx, tree)
}

func verifyProviderTree(b *KubectlBackend, ctx context.Context, tree ReleaseTree) error {
	root, err := os.OpenRoot(tree.Root)
	if err != nil {
		return err
	}

	fingerprint, hashErr := fingerprintRelease(ctx, root)
	closeErr := root.Close()

	if hashErr != nil {
		return hashErr
	}

	if closeErr != nil {
		return closeErr
	}

	if fingerprint != tree.fingerprint {
		return errors.New("provider release tree changed")
	}

	_, err = b.command(ctx, nil, "apply", "--server-side", "--force-conflicts", "-k", tree.Kustomization)

	return err
}

func (b *KubectlBackend) Policy(ctx context.Context, raw []byte) error {
	if !bytes.Equal(raw, b.approved.NetworkPolicy) {
		return errors.New("policy input differs from approved plan")
	}

	_, err := b.command(ctx, raw, "apply", "--server-side", "-f", "-")

	return err
}

// WaitManagement observes CRD establishment and the controller rollout. It
// does not independently attest to live HostAgent capability.
func (b *KubectlBackend) WaitManagement(ctx context.Context) error {
	for _, crd := range []string{"clusters.cluster.x-k8s.io", "hypervisorclusters.infrastructure.cluster.x-k8s.io", "hypervisorclustertemplates.infrastructure.cluster.x-k8s.io", "hypervisormachines.infrastructure.cluster.x-k8s.io", "hypervisormachinetemplates.infrastructure.cluster.x-k8s.io"} {
		if _, err := b.command(ctx, nil, "wait", "--for=condition=Established", "customresourcedefinition/"+crd, "--timeout=5m"); err != nil {
			return fmt.Errorf("wait for %s: %w", crd, err)
		}
	}

	_, err := b.command(
		ctx,
		nil,
		"-n",
		hypervisorNamespace,
		"rollout",
		"status",
		"deployment/controller-manager",
		"--timeout=5m",
	)

	return err
}
