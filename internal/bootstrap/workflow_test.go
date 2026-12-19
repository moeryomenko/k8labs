package bootstrap

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

type recordingBackend struct {
	calls []string
	fail  string
}

func (r *recordingBackend) record(name string) error {
	r.calls = append(r.calls, name)
	if r.fail == name {
		return errors.New("injected failure")
	}

	return nil
}
func (r *recordingBackend) Check(context.Context, Prepared) error { return r.record(commandCheck) }
func (r *recordingBackend) DNS(context.Context, string) error     { return r.record("dns") }
func (r *recordingBackend) CertManager(context.Context) error     { return r.record("cert-manager") }

func (r *recordingBackend) WaitCertManager(context.Context) error {
	return r.record("cert-manager readiness")
}
func (r *recordingBackend) Core(context.Context, []byte) error { return r.record("core") }
func (r *recordingBackend) Credentials(context.Context, [][]byte) error {
	return r.record("credentials")
}

func (r *recordingBackend) Provider(context.Context, ReleaseTree) error {
	return r.record("provider")
}
func (r *recordingBackend) Policy(context.Context, []byte) error { return r.record("policy") }
func (r *recordingBackend) WaitManagement(context.Context) error {
	return r.record("management readiness")
}

func TestBootstrapWorkflowWithInjectedBackend(t *testing.T) {
	in := validInputs(t)

	plan, err := Prepare(in)
	if err != nil {
		t.Fatal(err)
	}

	archive, digest := releaseArchive(t)

	destination := t.TempDir()
	if err := os.Chmod(destination, 0o700); err != nil {
		t.Fatal(err)
	}

	tree, err := MaterializeRelease(
		boundedTestContext(t),
		archive,
		destination,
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

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	backend := &recordingBackend{}
	changed := plan
	changed.CoreComponents = append([]byte(nil), plan.CoreComponents...)

	changed.CoreComponents[0] ^= 1
	if err := Run(ctx, changed, backend); err == nil || len(backend.calls) != 0 {
		t.Fatal("mutated prepared plan reached backend")
	}

	if err := Run(ctx, plan, backend); err != nil {
		t.Fatal(err)
	}

	want := []string{
		commandCheck,
		"dns",
		commandCheck,
		"cert-manager",
		commandCheck,
		"cert-manager readiness",
		commandCheck,
		"core",
		commandCheck,
		"credentials",
		commandCheck,
		"provider",
		commandCheck,
		"policy",
		commandCheck,
		"management readiness",
		commandCheck,
	}
	if !reflect.DeepEqual(backend.calls, want) {
		t.Fatalf("calls %v", backend.calls)
	}

	backend = &recordingBackend{fail: "provider"}
	if err := Run(ctx, plan, backend); err == nil || !reflect.DeepEqual(backend.calls, want[:12]) {
		t.Fatalf("continued after failure: %v", backend.calls)
	}

	backend = &recordingBackend{fail: commandCheck}
	if err := Run(ctx, plan, backend); err == nil || !reflect.DeepEqual(backend.calls, []string{commandCheck}) {
		t.Fatal("precondition failure did not stop effects")
	}

	backend = &recordingBackend{}
	if err := Run(context.Background(), plan, backend); err == nil || len(backend.calls) != 0 {
		t.Fatal("unbounded bootstrap accepted")
	}

	cancelled, stop := context.WithCancel(ctx)
	stop()

	if err := Run(cancelled, plan, backend); err == nil || len(backend.calls) != 0 {
		t.Fatal("cancelled bootstrap performed effects")
	}

	other := filepath.Join(tree.Root, "config", "rbac", "preserved.yaml")
	if err := os.WriteFile(other, []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := BindReleaseTree(boundedTestContext(t), plan, tree); err == nil {
		t.Fatal("accepted changed unrelated release file")
	}

	backend = &recordingBackend{}
	if err := Run(ctx, plan, backend); err == nil || len(backend.calls) != 0 {
		t.Fatal("changed release reached backend")
	}

	if err := os.WriteFile(other, []byte("kind: Role\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(tree.Root, providerDeploymentPath), []byte("tamper"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := BindReleaseTree(boundedTestContext(t), plan, tree); err == nil {
		t.Fatal("accepted mismatched release tree")
	}
}
