package cluster

import (
	"slices"
	"strings"
	"testing"
)

const (
	testStalledEvents = "38m   Warning   FailedClusterPKI          hypervisorcontrolplane/k8labs-qjwt6   failed to ensure cluster PKI Secret: ensure control-plane network \"k8labs-6m75n\": rpc error: code = Internal desc = ensure network: internal: dial \"/run/user/1000/k8snet/control.sock\": dial unix /run/user/1000/k8snet/control.sock: connect: connection refused\n" +
		"36m   Warning   AddressNotFound           hypervisorconfig/k8labs-md-0-abc      Cluster \"k8labs\" has no control-plane machine with an internal IP\n"

	testHealthyEvents = "5m   Normal   TopologyCreate   cluster/k8labs   Created MachineDeployment \"default/k8labs-md-0\"\n"

	testPortConflictEvents = `E1103 00:17:38  "Reconciler error" err="agent ensure port \"k8labs-9jr4x-0\": host-agent operation conflict: rpc error: code = Aborted desc = host-agent operation conflict: port \"k8labs-9jr4x-0\" is owned by \"227ee677-ee4e-47af-9ba1-8e1545926a54\""`

	testAffectedProviderLock = "cluster_api_hypervisor:\n  version: v0.3.17\n"

	testUnaffectedProviderLock = "cluster_api_hypervisor:\n  version: v0.3.18\n"

	testUnrelatedProviderVersion = "v0.3.18"

	testLoopbackContext = "kind-k8labs-mgmt"
)

func TestDiagnoseConstantsMatchLegacy(t *testing.T) {
	if NetworkUnreachable != "connection refused" {
		t.Fatalf("NetworkUnreachable = %q", NetworkUnreachable)
	}

	if LoopbackSymptom != "PublishedPort" {
		t.Fatalf("LoopbackSymptom = %q", LoopbackSymptom)
	}

	if LoopbackScript != "scripts/provider_loopback_forward.py" {
		t.Fatalf("LoopbackScript = %q", LoopbackScript)
	}

	if EventTimeoutSeconds != 30 {
		t.Fatalf("EventTimeoutSeconds = %d", EventTimeoutSeconds)
	}

	if NodeAdminKubeconfig != "/etc/kubernetes/super-admin.conf" {
		t.Fatalf("NodeAdminKubeconfig = %q", NodeAdminKubeconfig)
	}

	if KnownAffectedProvider != "v0.3.17" {
		t.Fatalf("KnownAffectedProvider = %q", KnownAffectedProvider)
	}
}

func TestDiagnoseRecognisesUnreachableNetwork(t *testing.T) {
	diagnosis := ClassifyEvents(testStalledEvents)
	if !diagnosis.NetworkUnreachable {
		t.Fatal("network_unreachable not detected")
	}

	if !diagnosis.KubeconfigMissing {
		t.Fatal("kubeconfig_missing not detected")
	}

	if diagnosis.PortConflict {
		t.Fatal("unexpected port conflict")
	}

	if !diagnosis.Stalled() {
		t.Fatal("diagnosis must be stalled")
	}

	if len(diagnosis.Messages) != 2 {
		t.Fatalf("messages = %v, want 2 relevant events", diagnosis.Messages)
	}

	if !strings.Contains(diagnosis.Messages[0], "dial unix /run/user/1000/k8snet/control.sock") {
		t.Fatalf("first message = %q", diagnosis.Messages[0])
	}

	rendered := diagnosis.Render(testLoopbackContext)
	if !containsLine(rendered, "k8labs network setup") {
		t.Fatalf("render missing network setup guidance: %v", rendered)
	}

	if !containsLine(rendered, LoopbackScript) {
		t.Fatalf("render missing loopback script reference: %v", rendered)
	}

	if !containsLine(rendered, LoopbackSymptom) {
		t.Fatalf("render missing loopback symptom: %v", rendered)
	}
}

func TestDiagnoseIsQuietOnHealthyCluster(t *testing.T) {
	diagnosis := ClassifyEvents(testHealthyEvents)
	if diagnosis.Stalled() {
		t.Fatalf("healthy cluster reported stalled: %+v", diagnosis)
	}

	if len(diagnosis.Messages) != 0 {
		t.Fatalf("healthy messages = %v", diagnosis.Messages)
	}

	if rendered := diagnosis.Render(testLoopbackContext); len(rendered) != 0 {
		t.Fatalf("healthy render = %v, want empty", rendered)
	}
}

func TestDiagnoseOnlyFlagsKnownAffectedProvider(t *testing.T) {
	if !ProviderNeedsLoopbackWorkaround(KnownAffectedProvider) {
		t.Fatal("known affected provider must need the workaround")
	}

	for _, version := range []string{testUnrelatedProviderVersion, "", "0.3.17", "v0.3.17-rc1"} {
		if ProviderNeedsLoopbackWorkaround(version) {
			t.Fatalf("version %q unexpectedly needs the workaround", version)
		}
	}

	affected, err := ProviderLockNeedsLoopbackWorkaround([]byte(testAffectedProviderLock))
	if err != nil {
		t.Fatalf("parse affected lock: %v", err)
	}

	if !affected {
		t.Fatal("affected lock must need the workaround")
	}

	unaffected, err := ProviderLockNeedsLoopbackWorkaround([]byte(testUnaffectedProviderLock))
	if err != nil {
		t.Fatalf("parse unaffected lock: %v", err)
	}

	if unaffected {
		t.Fatal("unaffected lock must not need the workaround")
	}

	if _, err := ProviderLockNeedsLoopbackWorkaround([]byte("kind:\n  version: v0.33.0\n")); err == nil ||
		!strings.Contains(err.Error(), "cluster_api_hypervisor.version") {
		t.Fatalf("missing provider version error = %v", err)
	}

	if _, err := ProviderLockNeedsLoopbackWorkaround([]byte("cluster_api_hypervisor:\n  version: 1\n")); err == nil {
		t.Fatal("non-string provider version must fail to decode")
	}

	if _, err := ProviderLockNeedsLoopbackWorkaround([]byte("cluster_api_hypervisor: [unterminated")); err == nil {
		t.Fatal("malformed lock must fail to parse")
	}
}

func TestDiagnoseScriptHelpers(t *testing.T) {
	path := LoopbackScriptPath("lab")
	want := "lab/scripts/provider_loopback_forward.py"

	if path != want {
		t.Fatalf("LoopbackScriptPath = %q, want %q", path, want)
	}

	if got := ScriptExists(path, func(candidate string) bool { return candidate == path }); !got {
		t.Fatalf("ScriptExists(%q) = false, want true", path)
	}

	if ScriptExists(path, func(candidate string) bool { return candidate == want+"-missing" }) {
		t.Fatal("ScriptExists reported a missing script as present")
	}

	if ScriptExists(path, nil) {
		t.Fatal("ScriptExists with nil predicate must be false")
	}
}

func TestDiagnoseEventsSpecReadsNamespace(t *testing.T) {
	args := EventsArgs(testLoopbackContext, "default")
	wantArgs := []string{
		"--context", "kind-k8labs-mgmt",
		"-n", "default",
		"get", "events",
		"--sort-by=.lastTimestamp",
	}

	if !slices.Equal(args, wantArgs) {
		t.Fatalf("EventsArgs = %v, want %v", args, wantArgs)
	}

	spec := EventsSpec("kubectl", testLoopbackContext, "default")
	wantSpec := []string{
		"kubectl",
		"--context", "kind-k8labs-mgmt",
		"-n", "default",
		"get", "events",
		"--sort-by=.lastTimestamp",
	}

	if !slices.Equal(spec, wantSpec) {
		t.Fatalf("EventsSpec = %v, want %v", spec, wantSpec)
	}
}

func TestDiagnoseBlamesHostRouteOnlyWhenNodeAnswers(t *testing.T) {
	server := "https://10.89.0.46:6443"

	fromHost := ClassifyFailure(
		"`kubectl ... get --raw /healthz` failed with exit code 1",
		true,
		server,
	)
	if !fromHost.HostRoute() {
		t.Fatal("node answering must blame the host route")
	}

	if fromHost.Reachable() {
		t.Fatal("unreachable probe reported reachable")
	}

	if fromHost.Kind != APIProbeUnreachableButHealthy || fromHost.Server != server {
		t.Fatalf("host route probe = %+v", fromHost)
	}

	rendered := fromHost.Render()
	if !containsLine(rendered, "ip route get") {
		t.Fatalf("render missing ip route get: %v", rendered)
	}

	if !containsLine(rendered, "KUBECONFIG="+NodeAdminKubeconfig) {
		t.Fatalf("render missing super-admin kubeconfig hint: %v", rendered)
	}

	if len(rendered) != 3 {
		t.Fatalf("host route render line count = %d, want 3: %v", len(rendered), rendered)
	}

	down := ClassifyFailure("connection refused", false, server)
	if down.HostRoute() {
		t.Fatal("node down must not blame the host route")
	}

	if down.Reachable() || down.Kind != APIProbeUnreachable || down.Reason != "connection refused" {
		t.Fatalf("down probe = %+v", down)
	}

	wantDown := []string{
		"the management apiserver did not answer from the host or from its node: connection refused",
	}
	if got := down.Render(); !slices.Equal(got, wantDown) {
		t.Fatalf("down render = %v, want %v", got, wantDown)
	}

	reachable := APIProbe{Kind: APIProbeReachable}
	if !reachable.Reachable() || reachable.HostRoute() {
		t.Fatalf("reachable probe = %+v", reachable)
	}

	if rendered := reachable.Render(); len(rendered) != 0 {
		t.Fatalf("reachable render = %v, want empty", rendered)
	}
}

func TestDiagnoseRecognisesStalePortOwner(t *testing.T) {
	diagnosis := ClassifyEvents(testPortConflictEvents)
	if !diagnosis.PortConflict {
		t.Fatal("port conflict not detected")
	}

	if !diagnosis.Stalled() {
		t.Fatal("port conflict must be stalled")
	}

	if diagnosis.NetworkUnreachable || diagnosis.KubeconfigMissing {
		t.Fatalf("unexpected extra flags: %+v", diagnosis)
	}

	if len(diagnosis.Messages) != 1 || !strings.Contains(diagnosis.Messages[0], "227ee677-ee4e-47af-9ba1-8e1545926a54") {
		t.Fatalf("messages lost owner info: %v", diagnosis.Messages)
	}

	rendered := diagnosis.Render(testLoopbackContext)
	if !containsLine(rendered, "capi_name") {
		t.Fatalf("render missing capi_name guidance: %v", rendered)
	}

	if !containsLine(rendered, "HostAgent inventory") {
		t.Fatalf("render missing inventory guidance: %v", rendered)
	}

	if len(rendered) != 2 || rendered[1] != "  "+testPortConflictEvents {
		t.Fatalf("port conflict render = %v", rendered)
	}
}

func TestDiagnoseRenderOrderAndWording(t *testing.T) {
	diagnosis := ClusterAPIDiagnosis{
		NetworkUnreachable: true,
		KubeconfigMissing:  true,
		PortConflict:       true,
		Messages:           []string{"first event", "second event"},
	}

	want := []string{
		"the provider could not reach k8netd's control socket, so no control-plane VM was " +
			"created: run `k8labs network setup` and make sure k8netd.service is active for the " +
			"user that owns /run/user/<uid>/k8snet/control.sock",
		"the HostAgent refused a port because its inventory still records another owner: the " +
			"record survives the object that created it, so a cluster deleted and re-created " +
			"under the same name is refused. Recreate with a fresh name " +
			"(`clusters.<name>.capi_name`) or clear the record from the HostAgent inventory",
		"the provider did not publish the workload kubeconfig: a control-plane VM must start " +
			"and answer first. The pinned provider image also probes the workload apiserver on " +
			"its own loopback (PublishedPort); the committed workaround is " +
			"`python3 scripts/provider_loopback_forward.py --context kind-k8labs-mgmt`, run once " +
			"the control-plane VM has published its ports",
		"  first event",
		"  second event",
	}

	got := diagnosis.Render(testLoopbackContext)
	if !slices.Equal(got, want) {
		t.Fatalf("render = %#v, want %#v", got, want)
	}

	messagesOnly := ClusterAPIDiagnosis{Messages: []string{"only message"}}
	if messagesOnly.Stalled() {
		t.Fatal("messages alone must not set stalled")
	}

	if got := messagesOnly.Render(testLoopbackContext); !slices.Equal(got, []string{"  only message"}) {
		t.Fatalf("messages-only render = %v", got)
	}
}

func TestDiagnoseClassifyEventsEdgeCases(t *testing.T) {
	tests := []struct {
		name       string
		events     string
		network    bool
		kubeconfig bool
		port       bool
		messages   []string
	}{
		{
			name:   "connection refused without ensure network is ignored",
			events: "dial unix /run/user/1000/k8snet/control.sock: connect: connection refused",
		},
		{
			name:   "ensure network without connection refused is ignored",
			events: "ensure network: internal: dial unix /run/user/1000/k8snet/control.sock",
		},
		{
			name:   "owned without is is ignored",
			events: "port owned by someone",
		},
		{
			name:    "network dial error",
			events:  "  ensure network: dial unix /run/user/1000/k8snet/control.sock: connect: connection refused  \n",
			network: true,
			messages: []string{
				"ensure network: dial unix /run/user/1000/k8snet/control.sock: connect: connection refused",
			},
		},
		{
			name:       "missing control plane machine",
			events:     "Cluster \"k8labs\" has no control-plane machine with an internal IP\n",
			kubeconfig: true,
			messages:   []string{"Cluster \"k8labs\" has no control-plane machine with an internal IP"},
		},
		{
			name:     "port owned by another owner",
			events:   "ensure port \"p\": port \"p\" is owned by \"owner\"\n",
			port:     true,
			messages: []string{"ensure port \"p\": port \"p\" is owned by \"owner\""},
		},
		{
			name:       "all conditions in one line",
			events:     "ensure network connection refused no control-plane machine with an internal IP is owned by owner\n",
			network:    true,
			kubeconfig: true,
			port:       true,
			messages: []string{
				"ensure network connection refused no control-plane machine with an internal IP is owned by owner",
			},
		},
		{
			name:     "multiple relevant lines keep order",
			events:   "port is owned by first\nget events\nensure network: connection refused\n",
			network:  true,
			port:     true,
			messages: []string{"port is owned by first", "ensure network: connection refused"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ClassifyEvents(tt.events)
			if got.NetworkUnreachable != tt.network ||
				got.KubeconfigMissing != tt.kubeconfig ||
				got.PortConflict != tt.port {
				t.Fatalf(
					"flags = network:%t kubeconfig:%t port:%t, want network:%t kubeconfig:%t port:%t",
					got.NetworkUnreachable,
					got.KubeconfigMissing,
					got.PortConflict,
					tt.network,
					tt.kubeconfig,
					tt.port,
				)
			}

			if !slices.Equal(got.Messages, tt.messages) {
				t.Fatalf("messages = %v, want %v", got.Messages, tt.messages)
			}
		})
	}
}

func containsLine(lines []string, fragment string) bool {
	for _, line := range lines {
		if strings.Contains(line, fragment) {
			return true
		}
	}

	return false
}
