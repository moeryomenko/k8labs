package cluster

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/moeryomenko/k8labs/internal/config"
)

const (
	testCallKind     = "kind"
	testCallAPI      = "api"
	testCallCAPI     = "capi"
	testCallWorkload = "workload"
	testCallNodes    = "nodes"

	testSnapshotID      = "2026-11-02T21-12-29Z"
	testOtherSnapshotID = "2026-11-01T00-00-00Z"
	testConfigYAML      = `schema_version: 1
default_cluster: k8labs
clusters:
  k8labs:
    kubernetes_version: v1.37.0
    control_plane:
      cpu: 2
      ram: 2048
      disk: 20480
    workers:
      - name: md-0
        class: default-worker
        replicas: 2
        machine:
          cpu: 2
          ram: 4096
          disk: 40960
`
)

type fakeProbe struct {
	facts   Facts
	calls   []string
	failing string
	err     error
}

func (p *fakeProbe) record(call string) error {
	p.calls = append(p.calls, call)

	if p.failing == call {
		if p.err != nil {
			return p.err
		}

		return errors.New("probe failure")
	}

	return nil
}

func (p *fakeProbe) KindPresent() (bool, error) {
	if err := p.record(testCallKind); err != nil {
		return false, err
	}

	return p.facts.KindPresent, nil
}

func (p *fakeProbe) APIReachable() (bool, error) {
	if err := p.record(testCallAPI); err != nil {
		return false, err
	}

	return p.facts.APIReachable, nil
}

func (p *fakeProbe) CAPIReady() (bool, error) {
	if err := p.record(testCallCAPI); err != nil {
		return false, err
	}

	return p.facts.CAPIReady, nil
}

func (p *fakeProbe) WorkloadApplied() (bool, error) {
	if err := p.record(testCallWorkload); err != nil {
		return false, err
	}

	return p.facts.WorkloadApplied, nil
}

func (p *fakeProbe) ReadyNodes() (ready, expected int, err error) {
	if err := p.record(testCallNodes); err != nil {
		return 0, 0, err
	}

	return p.facts.NodesReady, p.facts.NodesExpected, nil
}

func completeFacts() Facts {
	return Facts{
		KindPresent:     true,
		APIReachable:    true,
		CAPIReady:       true,
		WorkloadApplied: true,
		NodesReady:      2,
		NodesExpected:   2,
	}
}

func restorableSnapshot(id string) SnapshotAvailability {
	return SnapshotAvailability{
		Status: SnapshotRestorable,
		ID:     id,
		Reason: "verified",
	}
}

func unusableSnapshot(id string) SnapshotAvailability {
	return SnapshotAvailability{
		Status: SnapshotUnusable,
		ID:     id,
		Reason: "no PKI",
	}
}

func noneSnapshot() SnapshotAvailability {
	return SnapshotAvailability{Status: SnapshotNone}
}

func action(kind LifecycleActionKind) LifecycleAction {
	return LifecycleAction{Kind: kind}
}

func restoreAction(id string) LifecycleAction {
	return LifecycleAction{Kind: LifecycleRestore, Snapshot: id}
}

func freshRequest() RestoreRequest {
	return RestoreRequest{Kind: RestoreRequestFresh}
}

func namedRequest(id string) RestoreRequest {
	return RestoreRequest{Kind: RestoreRequestNamed, Snapshot: id}
}

func promptRequest(prompt RestorePrompt) RestoreRequest {
	return RestoreRequest{Kind: RestoreRequestPrompt, Prompt: prompt}
}

func stateConfig(t *testing.T) config.Config {
	t.Helper()

	cfg, err := config.Parse([]byte(testConfigYAML))
	if err != nil {
		t.Fatalf("parse config: %v", err)
	}

	return cfg
}

func TestDetectShortCircuitsAndClassifies(t *testing.T) {
	tests := []struct {
		name      string
		facts     Facts
		wantCalls []string
		wantState ClusterState
	}{
		{
			name:      "absent stops after kind",
			facts:     Facts{},
			wantCalls: []string{testCallKind},
			wantState: ClusterStateAbsent,
		},
		{
			name:      "kind up when api does not answer",
			facts:     Facts{KindPresent: true},
			wantCalls: []string{testCallKind, testCallAPI},
			wantState: ClusterStateKindUp,
		},
		{
			name:      "kind up when capi is not bootstrapped",
			facts:     Facts{KindPresent: true, APIReachable: true},
			wantCalls: []string{testCallKind, testCallAPI, testCallCAPI},
			wantState: ClusterStateKindUp,
		},
		{
			name: "kind up when workload is not applied",
			facts: Facts{
				KindPresent:  true,
				APIReachable: true,
				CAPIReady:    true,
			},
			wantCalls: []string{testCallKind, testCallAPI, testCallCAPI, testCallWorkload},
			wantState: ClusterStateKindUp,
		},
		{
			name: "workload up while nodes boot",
			facts: Facts{
				KindPresent:     true,
				APIReachable:    true,
				CAPIReady:       true,
				WorkloadApplied: true,
				NodesReady:      1,
				NodesExpected:   3,
			},
			wantCalls: []string{testCallKind, testCallAPI, testCallCAPI, testCallWorkload, testCallNodes},
			wantState: ClusterStateWorkloadUp,
		},
		{
			name:      "complete",
			facts:     completeFacts(),
			wantCalls: []string{testCallKind, testCallAPI, testCallCAPI, testCallWorkload, testCallNodes},
			wantState: ClusterStateComplete,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			probe := &fakeProbe{facts: tt.facts}

			facts, err := Detect(probe)
			if err != nil {
				t.Fatalf("Detect: %v", err)
			}

			if !slices.Equal(probe.calls, tt.wantCalls) {
				t.Fatalf("probe calls = %v, want %v", probe.calls, tt.wantCalls)
			}

			if facts != tt.facts {
				t.Fatalf("facts = %+v, want %+v", facts, tt.facts)
			}

			state := ClassifyClusterState(facts)
			if state != tt.wantState {
				t.Fatalf("state = %q, want %q", state, tt.wantState)
			}

			if state.NodesReady() != (tt.wantState == ClusterStateComplete) {
				t.Fatalf("NodesReady(%q) = %t", state, state.NodesReady())
			}
		})
	}
}

func TestDetectZeroExpectedNodesIsWorkloadUp(t *testing.T) {
	wantFacts := completeFacts()
	wantFacts.NodesReady = 0
	wantFacts.NodesExpected = 0

	probe := &fakeProbe{facts: wantFacts}

	facts, err := Detect(probe)
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}

	if got := ClassifyClusterState(facts); got != ClusterStateWorkloadUp {
		t.Fatalf("state = %q, want %q", got, ClusterStateWorkloadUp)
	}

	if got := ClassifyClusterState(facts); got.NodesReady() {
		t.Fatal("zero expected nodes must not report NodesReady")
	}
}

func TestDetectReturnsProbeFailures(t *testing.T) {
	tests := []struct {
		name      string
		failing   string
		wantCalls []string
	}{
		{name: testCallKind, failing: testCallKind, wantCalls: []string{testCallKind}},
		{name: testCallAPI, failing: testCallAPI, wantCalls: []string{testCallKind, testCallAPI}},
		{name: testCallCAPI, failing: testCallCAPI, wantCalls: []string{testCallKind, testCallAPI, testCallCAPI}},
		{
			name:      testCallWorkload,
			failing:   testCallWorkload,
			wantCalls: []string{testCallKind, testCallAPI, testCallCAPI, testCallWorkload},
		},
		{
			name:      testCallNodes,
			failing:   testCallNodes,
			wantCalls: []string{testCallKind, testCallAPI, testCallCAPI, testCallWorkload, testCallNodes},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			probeErr := errors.New("kubectl missing")
			probe := &fakeProbe{
				facts:   completeFacts(),
				failing: tt.failing,
				err:     probeErr,
			}

			facts, err := Detect(probe)
			if !errors.Is(err, probeErr) {
				t.Fatalf("Detect error = %v, want %v", err, probeErr)
			}

			if facts != (Facts{}) {
				t.Fatalf("facts on error = %+v, want zero value", facts)
			}

			if !slices.Equal(probe.calls, tt.wantCalls) {
				t.Fatalf("probe calls = %v, want %v", probe.calls, tt.wantCalls)
			}
		})
	}
}

func TestDetectRejectsNilProbe(t *testing.T) {
	if _, err := Detect(nil); err == nil {
		t.Fatal("Detect(nil) unexpectedly succeeded")
	}
}

func TestExpectedNodesCountsControlPlaneAndWorkers(t *testing.T) {
	cfg := stateConfig(t)

	cluster := cfg.Clusters["k8labs"]
	if got := ExpectedNodes(cluster); got != 3 {
		t.Fatalf("ExpectedNodes = %d, want 3", got)
	}

	cluster.Workers = append(cluster.Workers, config.Worker{Name: "md-1", Replicas: 2})
	if got := ExpectedNodes(cluster); got != 5 {
		t.Fatalf("ExpectedNodes with two workers = %d, want 5", got)
	}

	if got := ExpectedNodes(config.Cluster{}); got != 1 {
		t.Fatalf("ExpectedNodes without workers = %d, want 1", got)
	}
}

func TestFactsBootstrapped(t *testing.T) {
	tests := []struct {
		name         string
		api          bool
		capi         bool
		bootstrapped bool
	}{
		{name: "neither", api: false, capi: false, bootstrapped: false},
		{name: "api only", api: true, capi: false, bootstrapped: false},
		{name: "capi only", api: false, capi: true, bootstrapped: false},
		{name: "both", api: true, capi: true, bootstrapped: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			facts := Facts{APIReachable: tt.api, CAPIReady: tt.capi}
			if got := facts.Bootstrapped(); got != tt.bootstrapped {
				t.Fatalf("Bootstrapped() = %t, want %t", got, tt.bootstrapped)
			}
		})
	}
}

func TestClassifySnapshot(t *testing.T) {
	damaged := ClassifySnapshot(testSnapshotID, []string{
		"etcd.db: SHA-256 does not match metadata",
	}, true)

	wantDamaged := "snapshot " + testSnapshotID +
		" fails verification: etcd.db: SHA-256 does not match metadata"
	if damaged.Status != SnapshotUnusable || damaged.ID != testSnapshotID || damaged.Restorable() {
		t.Fatalf("damaged = %+v", damaged)
	}

	if damaged.Reason != wantDamaged {
		t.Fatalf("damaged reason = %q, want %q", damaged.Reason, wantDamaged)
	}

	multiple := ClassifySnapshot(testSnapshotID, []string{"first", "second"}, true)
	if multiple.Reason != "snapshot "+testSnapshotID+" fails verification: first; second" {
		t.Fatalf("multiple problem reason = %q", multiple.Reason)
	}

	both := ClassifySnapshot(testSnapshotID, []string{"first"}, false)
	if both.Status != SnapshotUnusable || !strings.Contains(both.Reason, "fails verification") {
		t.Fatalf("problems must win over missing PKI: %+v", both)
	}

	old := ClassifySnapshot(testSnapshotID, nil, false)
	wantOld := "snapshot " + testSnapshotID +
		" does not carry kind-pki.tar, so a recreated Kind cluster cannot serve it (" +
		KindRecreateLimitation + "); recreate the cluster fresh"

	if old.Status != SnapshotUnusable || old.Restorable() || old.ID != testSnapshotID {
		t.Fatalf("old = %+v", old)
	}

	if old.Reason != wantOld {
		t.Fatalf("old reason = %q, want %q", old.Reason, wantOld)
	}

	good := ClassifySnapshot(testSnapshotID, []string{}, true)
	wantGood := "snapshot " + testSnapshotID +
		" verifies and carries the Kind PKI archive, so a recreated cluster serves its keyspace"

	if good.Status != SnapshotRestorable || !good.Restorable() || good.ID != testSnapshotID {
		t.Fatalf("good = %+v", good)
	}

	if good.Reason != wantGood {
		t.Fatalf("good reason = %q, want %q", good.Reason, wantGood)
	}

	if noneSnapshot().Restorable() || noneSnapshot().ID != "" {
		t.Fatalf("none snapshot = %+v", noneSnapshot())
	}

	if SnapshotStatus("none") != SnapshotNone || SnapshotNone == "" {
		t.Fatal("SnapshotNone must be the explicit none status")
	}
}

func TestKindRecreateLimitationMatchesLegacyWording(t *testing.T) {
	const want = "this snapshot does not carry kind-pki.tar, so a recreated Kind cluster " +
		"cannot be made to serve it: the recreated node mints a new kubernetes PKI, and " +
		"the CNI and controllers reject the restored API server's certificates (`x509: " +
		"certificate signed by unknown authority`). The etcd keyspace itself restores " +
		"(see docs/etcd-restore-procedure.md). Recreate the cluster fresh with " +
		"`k8labs cluster up` and rebuild the index from capi-state.yaml, or take a new " +
		"snapshot with this build, which records the PKI archive."

	if KindRecreateLimitation != want {
		t.Fatalf("KindRecreateLimitation = %q, want %q", KindRecreateLimitation, want)
	}
}

func TestRestoreRequestFromOptions(t *testing.T) {
	tests := []struct {
		name    string
		options UpOptions
		prompt  RestorePrompt
		want    RestoreRequest
	}{
		{
			name: "force fresh wins over named snapshot",
			options: UpOptions{
				ForceFresh:   true,
				FromSnapshot: testSnapshotID,
				Yes:          true,
			},
			prompt: RestorePromptAsk,
			want:   freshRequest(),
		},
		{
			name:    "named snapshot",
			options: UpOptions{FromSnapshot: testSnapshotID},
			prompt:  RestorePromptAsk,
			want:    namedRequest(testSnapshotID),
		},
		{
			name:    "prompt assumes yes",
			options: UpOptions{},
			prompt:  AssumeRestorePrompt(true),
			want:    promptRequest(RestorePromptAssumeYes),
		},
		{
			name:    "prompt assumes no",
			options: UpOptions{},
			prompt:  AssumeRestorePrompt(false),
			want:    promptRequest(RestorePromptAssumeNo),
		},
		{
			name:    "prompt asks",
			options: UpOptions{},
			prompt:  RestorePromptAsk,
			want:    promptRequest(RestorePromptAsk),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := RestoreRequestFromOptions(tt.options, tt.prompt); got != tt.want {
				t.Fatalf("RestoreRequestFromOptions = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestRestorePromptForMode(t *testing.T) {
	tests := []struct {
		name    string
		mode    RestoreMode
		yes     bool
		want    RestorePrompt
		wantErr string
	}{
		{name: "prompt asks without yes", mode: RestoreModePrompt, want: RestorePromptAsk},
		{name: "prompt assumes restore with yes", mode: RestoreModePrompt, yes: true, want: RestorePromptAssumeYes},
		{name: "restore assumes yes", mode: RestoreModeRestore, want: RestorePromptAssumeYes},
		{name: "restore ignores yes", mode: RestoreModeRestore, yes: true, want: RestorePromptAssumeYes},
		{name: "fresh assumes no", mode: RestoreModeFresh, want: RestorePromptAssumeNo},
		{name: "fresh with yes still refuses restore", mode: RestoreModeFresh, yes: true, want: RestorePromptAssumeNo},
		{name: "invalid mode", mode: RestoreMode("maybe"), wantErr: `invalid restore mode "maybe"`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := RestorePromptForMode(tt.mode, tt.yes)
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("error = %v, want %q", err, tt.wantErr)
				}

				return
			}

			if err != nil {
				t.Fatalf("RestorePromptForMode: %v", err)
			}

			if got != tt.want {
				t.Fatalf("prompt = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestDecideAbsentRestoresOnlyWhenAsked(t *testing.T) {
	snapshot := restorableSnapshot(testSnapshotID)

	got := Decide(ClusterStateAbsent, snapshot, UpOptions{}, freshRequest())
	if got != action(LifecycleFresh) {
		t.Fatalf("fresh request = %+v, want fresh", got)
	}

	got = Decide(ClusterStateAbsent, snapshot, UpOptions{}, promptRequest(RestorePromptAssumeNo))
	if got != action(LifecycleFresh) {
		t.Fatalf("declined prompt = %+v, want fresh", got)
	}

	got = Decide(ClusterStateAbsent, snapshot, UpOptions{}, promptRequest(RestorePromptAssumeYes))
	if got != restoreAction(testSnapshotID) {
		t.Fatalf("accepted prompt = %+v, want restore", got)
	}

	got = Decide(ClusterStateAbsent, snapshot, UpOptions{}, promptRequest(RestorePromptAsk))
	if got != restoreAction(testSnapshotID) {
		t.Fatalf("unanswered prompt = %+v, want restore", got)
	}

	got = Decide(ClusterStateAbsent, snapshot, UpOptions{Force: true}, freshRequest())
	if got != action(LifecycleFresh) {
		t.Fatalf("force on absent cluster = %+v, want fresh", got)
	}
}

func TestDecideAbsentNeverRestoresUnusableSnapshot(t *testing.T) {
	snapshots := []SnapshotAvailability{
		noneSnapshot(),
		unusableSnapshot(testSnapshotID),
	}
	requests := []RestoreRequest{
		freshRequest(),
		promptRequest(RestorePromptAsk),
		promptRequest(RestorePromptAssumeYes),
		promptRequest(RestorePromptAssumeNo),
		namedRequest(testSnapshotID),
	}

	for _, snapshot := range snapshots {
		for _, request := range requests {
			if got := Decide(ClusterStateAbsent, snapshot, UpOptions{}, request); got != action(LifecycleFresh) {
				t.Fatalf("%+v with %+v = %+v, want fresh", snapshot, request, got)
			}
		}
	}
}

func TestDecideNamedSnapshotMustMatchClassifiedSnapshot(t *testing.T) {
	snapshot := restorableSnapshot(testSnapshotID)

	if got := Decide(ClusterStateAbsent, snapshot, UpOptions{}, namedRequest(testSnapshotID)); got != restoreAction(
		testSnapshotID,
	) {
		t.Fatalf("matching named on absent = %+v, want restore", got)
	}

	if got := Decide(ClusterStateAbsent, snapshot, UpOptions{}, namedRequest(testOtherSnapshotID)); got != action(
		LifecycleFresh,
	) {
		t.Fatalf("different named on absent = %+v, want fresh", got)
	}

	if got := Decide(ClusterStateComplete, snapshot, UpOptions{}, namedRequest(testSnapshotID)); got != restoreAction(
		testSnapshotID,
	) {
		t.Fatalf("matching named on complete = %+v, want restore", got)
	}

	if got := Decide(ClusterStateComplete, snapshot, UpOptions{}, namedRequest(testOtherSnapshotID)); got != action(
		LifecycleRecreate,
	) {
		t.Fatalf("different named on complete = %+v, want recreate", got)
	}

	unusable := unusableSnapshot(testSnapshotID)
	if got := Decide(ClusterStateAbsent, unusable, UpOptions{}, namedRequest(testSnapshotID)); got != action(
		LifecycleFresh,
	) {
		t.Fatalf("unusable named on absent = %+v, want fresh", got)
	}

	if got := Decide(ClusterStateComplete, unusable, UpOptions{}, namedRequest(testSnapshotID)); got != action(
		LifecycleRecreate,
	) {
		t.Fatalf("unusable named on complete = %+v, want recreate", got)
	}
}

func TestDecideComplete(t *testing.T) {
	tests := []struct {
		name     string
		snapshot SnapshotAvailability
		options  UpOptions
		request  RestoreRequest
		want     LifecycleAction
	}{
		{
			name:     "fresh leaves complete alone",
			snapshot: restorableSnapshot(testSnapshotID),
			request:  freshRequest(),
			want:     action(LifecycleNone),
		},
		{
			name:     "force recreates complete",
			snapshot: restorableSnapshot(testSnapshotID),
			options:  UpOptions{Force: true},
			request:  freshRequest(),
			want:     action(LifecycleRecreate),
		},
		{
			name:     "restore prompt restores",
			snapshot: restorableSnapshot(testSnapshotID),
			request:  promptRequest(RestorePromptAssumeYes),
			want:     restoreAction(testSnapshotID),
		},
		{
			name:     "unanswered prompt restores by default",
			snapshot: restorableSnapshot(testSnapshotID),
			request:  promptRequest(RestorePromptAsk),
			want:     restoreAction(testSnapshotID),
		},
		{
			name:     "declined prompt recreates complete",
			snapshot: restorableSnapshot(testSnapshotID),
			request:  promptRequest(RestorePromptAssumeNo),
			want:     action(LifecycleRecreate),
		},
		{
			name:     "named snapshot restores complete",
			snapshot: restorableSnapshot(testSnapshotID),
			request:  namedRequest(testSnapshotID),
			want:     restoreAction(testSnapshotID),
		},
		{
			name:     "unusable snapshot recreates complete",
			snapshot: unusableSnapshot(testSnapshotID),
			request:  promptRequest(RestorePromptAssumeNo),
			want:     action(LifecycleRecreate),
		},
		{
			name:     "unusable snapshot with ask recreates complete",
			snapshot: unusableSnapshot(testSnapshotID),
			request:  promptRequest(RestorePromptAsk),
			want:     action(LifecycleRecreate),
		},
		{
			name:     "unusable named snapshot recreates complete",
			snapshot: unusableSnapshot(testSnapshotID),
			request:  namedRequest(testSnapshotID),
			want:     action(LifecycleRecreate),
		},
		{
			name:     "no snapshot with prompt recreates complete",
			snapshot: noneSnapshot(),
			request:  promptRequest(RestorePromptAssumeYes),
			want:     action(LifecycleRecreate),
		},
		{
			name:     "force still restores a matching named snapshot",
			snapshot: restorableSnapshot(testSnapshotID),
			options:  UpOptions{Force: true},
			request:  namedRequest(testSnapshotID),
			want:     restoreAction(testSnapshotID),
		},
		{
			name:     "force recreates when named snapshot differs",
			snapshot: restorableSnapshot(testSnapshotID),
			options:  UpOptions{Force: true},
			request:  namedRequest(testOtherSnapshotID),
			want:     action(LifecycleRecreate),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Decide(ClusterStateComplete, tt.snapshot, tt.options, tt.request); got != tt.want {
				t.Fatalf("Decide = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestDecidePartialClustersAreRepairedInPlace(t *testing.T) {
	snapshot := restorableSnapshot(testSnapshotID)

	tests := []struct {
		name    string
		state   ClusterState
		options UpOptions
		request RestoreRequest
		want    LifecycleAction
	}{
		{
			name:    "workload up waits",
			state:   ClusterStateWorkloadUp,
			request: freshRequest(),
			want:    action(LifecycleWait),
		},
		{
			name:    "workload up ignores restore prompt",
			state:   ClusterStateWorkloadUp,
			request: promptRequest(RestorePromptAsk),
			want:    action(LifecycleWait),
		},
		{
			name:    "workload up ignores force and named snapshot",
			state:   ClusterStateWorkloadUp,
			options: UpOptions{Force: true},
			request: namedRequest(testSnapshotID),
			want:    action(LifecycleWait),
		},
		{
			name:    "kind up applies",
			state:   ClusterStateKindUp,
			request: freshRequest(),
			want:    action(LifecycleApply),
		},
		{
			name:    "kind up ignores restore prompt",
			state:   ClusterStateKindUp,
			request: promptRequest(RestorePromptAssumeYes),
			want:    action(LifecycleApply),
		},
		{
			name:    "kind up ignores force and named snapshot",
			state:   ClusterStateKindUp,
			options: UpOptions{Force: true},
			request: namedRequest(testSnapshotID),
			want:    action(LifecycleApply),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Decide(tt.state, snapshot, tt.options, tt.request); got != tt.want {
				t.Fatalf("Decide = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestDecideForceMatrixWithFreshRequest(t *testing.T) {
	tests := []struct {
		state ClusterState
		force bool
		want  LifecycleAction
	}{
		{state: ClusterStateAbsent, force: false, want: action(LifecycleFresh)},
		{state: ClusterStateAbsent, force: true, want: action(LifecycleFresh)},
		{state: ClusterStateKindUp, force: false, want: action(LifecycleApply)},
		{state: ClusterStateKindUp, force: true, want: action(LifecycleApply)},
		{state: ClusterStateWorkloadUp, force: false, want: action(LifecycleWait)},
		{state: ClusterStateWorkloadUp, force: true, want: action(LifecycleWait)},
		{state: ClusterStateComplete, force: false, want: action(LifecycleNone)},
		{state: ClusterStateComplete, force: true, want: action(LifecycleRecreate)},
	}

	for _, tt := range tests {
		got := Decide(
			tt.state,
			restorableSnapshot(testSnapshotID),
			UpOptions{Force: tt.force},
			freshRequest(),
		)
		if got != tt.want {
			t.Fatalf("Decide(%q, force=%t) = %+v, want %+v", tt.state, tt.force, got, tt.want)
		}
	}
}

func TestDecideDown(t *testing.T) {
	absent := DownFacts{}
	present := DownFacts{
		KindPresent:     true,
		WorkloadApplied: true,
		CloneComplete:   true,
	}

	tests := []struct {
		name    string
		facts   DownFacts
		options DownOptions
		want    DownAction
	}{
		{
			name:    "absent nothing",
			facts:   absent,
			options: DownOptions{},
			want:    DownNothing,
		},
		{
			name:    "absent stays nothing with no snapshot flags",
			facts:   absent,
			options: DownOptions{ManagementOnly: true, NoSnapshot: true},
			want:    DownNothing,
		},
		{
			name:    "present snapshots and stops",
			facts:   present,
			options: DownOptions{},
			want:    DownSnapshotAndStop,
		},
		{
			name:    "management only snapshots management",
			facts:   present,
			options: DownOptions{ManagementOnly: true},
			want:    DownSnapshotAndStopManagement,
		},
		{
			name:    "no snapshot deletes workload",
			facts:   present,
			options: DownOptions{NoSnapshot: true},
			want:    DownDeleteWorkloadNoSnapshot,
		},
		{
			name:    "no snapshot with management only keeps management handling",
			facts:   present,
			options: DownOptions{ManagementOnly: true, NoSnapshot: true},
			want:    DownSnapshotAndStopManagement,
		},
		{
			name:    "clone complete alone still decides",
			facts:   DownFacts{CloneComplete: true},
			options: DownOptions{},
			want:    DownSnapshotAndStop,
		},
		{
			name:    "workload applied alone still decides",
			facts:   DownFacts{WorkloadApplied: true},
			options: DownOptions{NoSnapshot: true},
			want:    DownDeleteWorkloadNoSnapshot,
		},
		{
			name:    "kind present alone still decides",
			facts:   DownFacts{KindPresent: true},
			options: DownOptions{ManagementOnly: true},
			want:    DownSnapshotAndStopManagement,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := DecideDown(tt.facts, tt.options); got != tt.want {
				t.Fatalf("DecideDown = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestDisplayNames(t *testing.T) {
	states := []struct {
		state ClusterState
		want  string
	}{
		{state: ClusterStateAbsent, want: "absent"},
		{state: ClusterStateKindUp, want: "kind-up"},
		{state: ClusterStateWorkloadUp, want: "workload-up"},
		{state: ClusterStateComplete, want: "complete"},
	}

	for _, tt := range states {
		if got := tt.state.Display(); got != tt.want {
			t.Fatalf("Display(%q) = %q, want %q", tt.state, got, tt.want)
		}
	}

	actions := []struct {
		action LifecycleAction
		want   string
	}{
		{action: action(LifecycleFresh), want: "fresh"},
		{action: action(LifecycleRepair), want: "repair"},
		{action: action(LifecycleApply), want: "apply"},
		{action: action(LifecycleWait), want: "wait"},
		{action: action(LifecycleNone), want: "none"},
		{action: action(LifecycleRecreate), want: "recreate"},
		{action: restoreAction("x"), want: "restore"},
	}

	for _, tt := range actions {
		if got := tt.action.Display(); got != tt.want {
			t.Fatalf("Display(%+v) = %q, want %q", tt.action, got, tt.want)
		}
	}
}
