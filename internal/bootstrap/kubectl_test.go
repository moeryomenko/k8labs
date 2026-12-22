package bootstrap

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/lockfile"
)

type fakeTarget struct {
	calls  int
	failAt int
}

func (g *fakeTarget) Check(ctx context.Context, target string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	if target != "kind-isolated" {
		return errors.New("wrong target")
	}

	g.calls++
	if g.calls == g.failAt {
		return errors.New("fence lost")
	}

	return nil
}

type fakeCommand struct {
	calls    [][]string
	inputs   [][]byte
	failAt   int
	corefile string
}

func (r *fakeCommand) Run(ctx context.Context, args []string, input []byte) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	r.calls = append(r.calls, append([]string(nil), args...))

	r.inputs = append(r.inputs, append([]byte(nil), input...))
	if len(r.calls) == r.failAt {
		return nil, errors.New("injected command failure")
	}

	if len(args) > 5 && args[4] == "get" {
		if r.corefile != "" {
			return json.Marshal(
				map[string]any{
					metadataLabel: map[string]string{"uid": "fake-uid", "resourceVersion": "5"},
					dataLabel:     map[string]string{"Corefile": r.corefile},
				},
			)
		}

		return []byte(
			`{"metadata":{"uid":"fake-uid","resourceVersion":"5"},"data":{"Corefile":".:53 {\n errors\n forward . /etc/resolv.conf\n}\n"}}`,
		), nil
	}

	return nil, nil
}

func TestKubectlBackendWithInjectedRunner(t *testing.T) {
	in := validInputs(t)

	plan, err := Prepare(in)
	if err != nil {
		t.Fatal(err)
	}

	archive, digest := releaseArchive(t)

	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	tree, err := MaterializeRelease(
		boundedTestContext(t),
		archive,
		dir,
		digest,
		in.ProviderImage,
		in.Material.Address,
		in.Material.ServerName,
	)
	if err != nil {
		t.Fatal(err)
	}

	plan, err = BindReleaseTree(boundedTestContext(t), plan, tree)
	if err != nil {
		t.Fatal(err)
	}

	cert := []byte("verified cert-manager fixture")
	hash := sha256.Sum256(cert)

	rawLock, err := os.ReadFile("../../versions.lock.yaml")
	if err != nil {
		t.Fatal(err)
	}

	canonical, err := lockfile.Canonical(rawLock)
	if err != nil {
		t.Fatal(err)
	}

	var lock map[string]any
	if err := json.Unmarshal(canonical, &lock); err != nil {
		t.Fatal(err)
	}

	fixtureHash := fmt.Sprintf("%x", hash)
	coreHash := sha256.Sum256(in.CoreComponents)
	lock["cert_manager"].(map[string]any)["manifest"].(map[string]any)["sha256"] = fixtureHash
	provider := lock["cluster_api_hypervisor"].(map[string]any)
	provider["source"].(map[string]any)["sha256"] = digest
	provider["image"].(map[string]any)["reference"] = in.ProviderImage

	for _, value := range lock["artifacts"].([]any) {
		item := value.(map[string]any)
		switch item["id"] {
		case "cert-manager-v1.21.2-manifest":
			item["sha256"] = fixtureHash
		case "cluster-api-v1.14.2-core-components":
			item["sha256"] = fmt.Sprintf("%x", coreHash)
		case "cluster-api-hypervisor-v0.3.22-source":
			item["sha256"] = digest
		}
	}

	for _, value := range lock["oci_images"].([]any) {
		item := value.(map[string]any)
		if item["id"] == "cluster-api-hypervisor" {
			item["reference"] = in.ProviderImage
		}
	}

	fixtureLock, err := json.Marshal(lock)
	if err != nil {
		t.Fatal(err)
	}

	runner, guard := &fakeCommand{}, &fakeTarget{}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	backend, err := NewKubectlBackend(ctx, "kind-isolated", cert, fixtureLock, plan, runner, guard)
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()

	if err := Run(ctx, plan, backend); err != nil {
		t.Fatal(err)
	}

	if len(runner.calls) != 17 {
		t.Fatalf("got %d commands", len(runner.calls))
	}

	for _, args := range runner.calls {
		if len(args) < 3 || !reflect.DeepEqual(args[:2], []string{"--context", "kind-isolated"}) {
			t.Fatalf("missing explicit target: %v", args)
		}
	}

	patch := strings.Join(runner.calls[1], " ")
	if !strings.Contains(patch, "--type=json") || !strings.Contains(patch, "/metadata/uid") ||
		!strings.Contains(patch, "/metadata/resourceVersion") ||
		!strings.Contains(patch, "/data/Corefile") {
		t.Fatal("DNS patch lacks observed identity preconditions")
	}

	if !strings.Contains(
		strings.Join(runner.calls[9], " "),
		"apply --server-side --force-conflicts -k "+tree.Kustomization,
	) {
		t.Fatalf("provider command %v", runner.calls[9])
	}

	if !strings.Contains(strings.Join(runner.calls[16], " "), "rollout status deployment/controller-manager") {
		t.Fatalf("readiness command %v", runner.calls[16])
	}

	for i, crd := range []string{"clusters.cluster.x-k8s.io", "hypervisorclusters.infrastructure.cluster.x-k8s.io", "hypervisorclustertemplates.infrastructure.cluster.x-k8s.io", "hypervisormachines.infrastructure.cluster.x-k8s.io", "hypervisormachinetemplates.infrastructure.cluster.x-k8s.io"} {
		if !strings.Contains(strings.Join(runner.calls[11+i], " "), "customresourcedefinition/"+crd) {
			t.Errorf("missing CRD readiness for %s", crd)
		}
	}

	if len(runner.inputs[5]) == 0 || len(runner.inputs[8]) == 0 {
		t.Fatal("credential objects not supplied")
	}

	before := len(runner.calls)
	if err := backend.Core(ctx, []byte("changed")); err == nil || len(runner.calls) != before {
		t.Fatal("unapproved core reached runner")
	}

	badCredentials := append([][]byte(nil), plan.Secrets...)

	badCredentials[3] = []byte("changed")
	if err := backend.Credentials(ctx, badCredentials); err == nil || len(runner.calls) != before {
		t.Fatal("unapproved credentials reached runner")
	}

	runner.corefile = plan.Corefile
	if err := backend.DNS(ctx, plan.Corefile); err != nil || len(runner.calls) != before+1 {
		t.Fatal("unchanged CoreDNS was patched")
	}

	guard.failAt = guard.calls + 1

	before = len(runner.calls)
	if err := backend.Core(ctx, plan.CoreComponents); err == nil || len(runner.calls) != before {
		t.Fatal("lost fence reached runner")
	}

	if _, err := NewKubectlBackend(ctx, "kind-isolated", []byte("tamper"), fixtureLock, plan, runner, guard); err == nil {
		t.Fatal("wrong digest accepted")
	}

	if _, err := NewKubectlBackend(ctx, "bad context", cert, fixtureLock, plan, runner, guard); err == nil {
		t.Fatal("invalid context accepted")
	}

	lock["cert_manager"].(map[string]any)["manifest"].(map[string]any)["sha256"] = strings.Repeat("0", 64)

	mismatch, err := json.Marshal(lock)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := NewKubectlBackend(ctx, "kind-isolated", cert, mismatch, plan, runner, guard); err == nil {
		t.Fatal("conflicting cert-manager pins accepted")
	}

	guard.failAt = 0

	backend.Close()

	before = len(runner.calls)
	if err := backend.Core(ctx, plan.CoreComponents); err == nil || len(runner.calls) != before {
		t.Fatal("closed backend reached runner")
	}
}
