package hostagent

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/agent"
)

type recordingInstall struct {
	calls []string
	fail  string
}

type networkFixture struct {
	raw   []byte
	calls int
}

func (f *networkFixture) ReadKindNetwork(context.Context) ([]byte, error) {
	f.calls++
	return f.raw, nil
}

func (r *recordingInstall) record(name string) error {
	r.calls = append(r.calls, name)
	if r.fail == name {
		return errors.New("injected failure")
	}

	return nil
}

func (r *recordingInstall) Check(context.Context, InstallPlan) error { return r.record(commandCheck) }

func (r *recordingInstall) Credentials(context.Context, InstallPlan) error {
	return r.record("credentials")
}
func (r *recordingInstall) Stage(context.Context, InstallPlan) error   { return r.record("stage") }
func (r *recordingInstall) Publish(context.Context, InstallPlan) error { return r.record("publish") }
func (r *recordingInstall) Reload(context.Context, InstallPlan) error  { return r.record("reload") }
func (r *recordingInstall) Restart(context.Context, InstallPlan) error { return r.record("restart") }

func (r *recordingInstall) Observe(context.Context, InstallPlan) error { return r.record("observe") }

func TestInstallWorkflowWithInjectedBackend(t *testing.T) {
	network := []byte(`[{"subnets":[{"subnet":"10.89.0.0/24","gateway":"10.89.0.1"}]}]`)
	in := agent.QuadletInputs{
		Image:           "example/provider@sha256:" + strings.Repeat("a", 64),
		Root:            "/owned/agent",
		RuntimeDir:      "/run/user/1000",
		UnitDir:         "/owned/units",
		CloudHypervisor: "/usr/bin/cloud-hypervisor",
	}

	plan, err := PlanInstall(network, "", in)
	if err != nil || plan.Address != "10.89.0.2" || !strings.Contains(plan.Unit, "IP=10.89.0.2") {
		t.Fatalf("plan: %+v %v", plan, err)
	}

	observation := &networkFixture{raw: network}
	observationFence := &fakeFence{}

	observeCtx, stopObservation := context.WithTimeout(context.Background(), time.Second)
	defer stopObservation()

	observed, err := DiscoverInstallPlan(observeCtx, observation, observationFence, "", in)
	if err != nil || observed != plan || observation.calls != 1 || observationFence.calls != 2 {
		t.Fatalf("observation: %+v %v", observed, err)
	}

	backend := &recordingInstall{}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := Install(ctx, plan, backend); err != nil {
		t.Fatal(err)
	}

	want := []string{commandCheck, "credentials", commandCheck, "stage", commandCheck, "publish", commandCheck}
	if !reflect.DeepEqual(backend.calls, want) {
		t.Fatalf("calls %v", backend.calls)
	}

	backend = &recordingInstall{}
	if err := Start(ctx, plan, backend); err != nil {
		t.Fatal(err)
	}

	startWant := []string{commandCheck, "reload", commandCheck, "restart", commandCheck, "observe", commandCheck}
	if !reflect.DeepEqual(backend.calls, startWant) {
		t.Fatalf("start calls %v", backend.calls)
	}

	backend = &recordingInstall{fail: "restart"}
	if err := Start(ctx, plan, backend); err == nil || !reflect.DeepEqual(backend.calls, startWant[:4]) {
		t.Fatal("start continued after restart failure")
	}

	backend = &recordingInstall{fail: "stage"}
	if err := Install(ctx, plan, backend); err == nil {
		t.Fatal("stage failure accepted")
	}

	if !reflect.DeepEqual(backend.calls, want[:4]) {
		t.Fatalf("continued after failure: %v", backend.calls)
	}

	backend = &recordingInstall{}
	if err := Install(context.Background(), plan, backend); err == nil || len(backend.calls) != 0 {
		t.Fatal("unbounded install accepted")
	}

	backend = &recordingInstall{fail: commandCheck}
	if err := Install(ctx, plan, backend); err == nil || !reflect.DeepEqual(backend.calls, []string{commandCheck}) {
		t.Fatal("precondition failure did not stop effects")
	}

	cancelled, stop := context.WithCancel(ctx)
	stop()

	backend = &recordingInstall{}
	if err := Install(cancelled, plan, backend); err == nil || len(backend.calls) != 0 {
		t.Fatal("cancelled install performed effects")
	}

	if _, err := PlanInstall(network, "10.89.0.255", in); err == nil {
		t.Fatal("broadcast address accepted")
	}
}
