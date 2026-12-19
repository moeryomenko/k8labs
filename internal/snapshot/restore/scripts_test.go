package restore

import (
	"strings"
	"testing"
)

func TestRestorePathValidationAndDisplay(t *testing.T) {
	valid := map[RestorePath]string{
		RestorePathEtcd:         RestorePathEtcd.Display(),
		RestorePathCheck:        RestorePathCheck.Display(),
		RestorePathKindRecreate: RestorePathKindRecreate.Display(),
	}

	for path, display := range valid {
		if !path.Valid() {
			t.Errorf("%q is not valid", path)
		}

		if path.Display() != display {
			t.Errorf("%q.Display() = %q, want %q", path, path.Display(), display)
		}

		if err := path.Validate(); err != nil {
			t.Errorf("%q rejected: %v", path, err)
		}

		parsed, err := ParseRestorePath(display)
		if err != nil || parsed != path {
			t.Errorf("ParseRestorePath(%q) = %q, %v", display, parsed, err)
		}
	}

	for _, value := range []string{"", "bogus", "Etcd", "kind_recreate"} {
		path := RestorePath(value)
		if path.Valid() {
			t.Errorf("%q accepted as valid", value)
		}

		requireErrorContains(t, path.Validate(), "invalid restore path")

		_, err := ParseRestorePath(value)
		requireErrorContains(t, err, "invalid restore path")
	}

	defaults := DefaultOptions()
	if defaults.Path != RestorePathEtcd || defaults.KindReadyTimeout != DefaultKindReadyTimeout {
		t.Fatalf("DefaultOptions() = %+v", defaults)
	}

	if got := DefaultRestoreOptions(); got != defaults {
		t.Fatalf("DefaultRestoreOptions() = %+v", got)
	}

	normalized, err := normalizeOptions(RestoreOptions{})
	if err != nil || normalized != defaults {
		t.Fatalf("normalizeOptions(zero) = %+v, %v", normalized, err)
	}
}

func TestRestoreArgumentsCarryOriginalIdentity(t *testing.T) {
	fixture := newTestFixture(t)
	_, metadata := writeSnapshot(t, fixture.layout, testID, true)

	args := RestoreArguments(metadata, RestoreSnapshotPath)
	want := []string{
		testEtcdutlVerb,
		testSnapshotVerb,
		testRestoreVerb,
		RestoreSnapshotPath,
		"--data-dir",
		RestoreStagingDir,
		"--name",
		testMember,
		testInitialClusterFlag,
		testMember + "=" + testPeerURL,
		testPeerURLsFlag,
		testPeerURL,
		"--initial-cluster-token",
		RestoreClusterToken,
	}

	if !equalStrings(args, want) {
		t.Fatalf("RestoreArguments = %#v, want %#v", args, want)
	}

	if len(args) != 14 || args[0] != testEtcdutlVerb || args[3] != RestoreSnapshotPath ||
		args[5] != RestoreStagingDir || args[7] != testMember {
		t.Fatalf("RestoreArguments shape = %#v", args)
	}

	override := RestoreArgumentsFor(
		metadata,
		"/snapshot/etcd.db",
		RecreatedPeerURL(testRecreatedIP),
	)
	recreatedPeer := RecreatedPeerURL(testRecreatedIP)

	for _, expected := range []string{
		"/snapshot/etcd.db",
		testInitialClusterFlag,
		testMember + "=" + recreatedPeer,
		testPeerURLsFlag,
		recreatedPeer,
	} {
		if !containsString(override, expected) {
			t.Fatalf("override args %#v lack %q", override, expected)
		}
	}
}

func TestInitialPeerURLFallbackAndReuse(t *testing.T) {
	fixture := newTestFixture(t)
	_, metadata := writeSnapshot(t, fixture.layout, testID, true)

	if got := InitialPeerURL(metadata); got != testPeerURL {
		t.Fatalf("InitialPeerURL(recorded) = %q", got)
	}

	for _, peerURL := range []string{"", "http://10.89.0.3:2380", "10.89.0.3:2380"} {
		candidate := metadata
		candidate.Etcd.PeerURL = peerURL

		if got := InitialPeerURL(candidate); got != "https://127.0.0.1:2380" {
			t.Fatalf("InitialPeerURL(%q) = %q", peerURL, got)
		}
	}

	if got := RecreatedPeerURL(testRecreatedIP); got != "https://10.89.0.42:2380" {
		t.Fatalf("RecreatedPeerURL = %q", got)
	}
}

func TestRestoreScriptBuildsMemberFromCopiedSnapshot(t *testing.T) {
	fixture := newTestFixture(t)
	_, metadata := writeSnapshot(t, fixture.layout, testID, true)

	arguments := RestoreArguments(metadata, RestoreSnapshotPath)
	script := RestoreScript(695, arguments)
	want := "set -e; rm -rf " + RestoreStagingDir + "; mkdir -p " + RestoreStagingDir +
		"; nsenter -t 695 -m -- /usr/local/bin/etcdutl snapshot restore " + RestoreSnapshotPath +
		" --data-dir " + RestoreStagingDir +
		" --name " + testMember +
		" --initial-cluster " + testMember + "=" + testPeerURL +
		" --initial-advertise-peer-urls " + testPeerURL +
		" --initial-cluster-token " + RestoreClusterToken +
		"; test -f " + RestoreStagingDir + "/member/snap/db"

	if script != want {
		t.Fatalf("RestoreScript =\n%q\nwant\n%q", script, want)
	}

	quoted := RestoreScript(
		1,
		[]string{testEtcdutlVerb, testSnapshotVerb, testRestoreVerb, "/var/lib/a b.db"},
	)
	if !strings.Contains(quoted, "'/var/lib/a b.db'") {
		t.Fatalf("RestoreScript does not quote spaced path: %s", quoted)
	}

	empty := RestoreScript(2, nil)
	if !strings.Contains(empty, "nsenter -t 2 -m -- /usr/local/bin/etcdutl") ||
		!strings.HasSuffix(empty, "; test -f "+RestoreStagingDir+"/member/snap/db") {
		t.Fatalf("RestoreScript empty arguments = %q", empty)
	}
}

func TestSwapMemberScriptKeepsPreviousMember(t *testing.T) {
	script := SwapMemberScript(RestoreStagingDir)
	want := "set -e; pkill -9 -x etcd || true; sleep 2; rm -rf " + PreviousMember +
		" && mv /var/lib/etcd/member " + PreviousMember +
		"; cp -a " + RestoreStagingDir + "/member /var/lib/etcd/member; " +
		"chmod 700 /var/lib/etcd/member /var/lib/etcd/member/snap /var/lib/etcd/member/wal; " +
		"nsenter -t $(pgrep -x etcd | head -1) -m -- " +
		"/usr/local/bin/etcdctl --endpoints https://127.0.0.1:2379 " +
		"--cacert /etc/kubernetes/pki/etcd/ca.crt " +
		"--cert /etc/kubernetes/pki/etcd/server.crt " +
		"--key /etc/kubernetes/pki/etcd/server.key endpoint health"

	if script != want {
		t.Fatalf("SwapMemberScript =\n%q\nwant\n%q", script, want)
	}
}

func TestRestartInstallAndManifestHelpers(t *testing.T) {
	restart := RestartPodScript("kube-apiserver.yaml")

	wantRestart := "set -e; cp -a /etc/kubernetes/manifests/kube-apiserver.yaml " +
		"/tmp/kube-apiserver.yaml.k8labs; sleep 1; " +
		"rm -f /etc/kubernetes/manifests/kube-apiserver.yaml; " +
		"mv /tmp/kube-apiserver.yaml.k8labs /etc/kubernetes/manifests/kube-apiserver.yaml"
	if restart != wantRestart {
		t.Fatalf("RestartPodScript = %q, want %q", restart, wantRestart)
	}

	install := InstallMemberScript(RestoreStagingDir)

	wantInstall := "set -e; rm -rf /var/lib/etcd/member; cp -a " + RestoreStagingDir +
		"/member /var/lib/etcd/member; " +
		"chmod 700 /var/lib/etcd/member /var/lib/etcd/member/snap /var/lib/etcd/member/wal"
	if install != wantInstall {
		t.Fatalf("InstallMemberScript = %q, want %q", install, wantInstall)
	}

	manifests := ControlPlaneManifests()

	wantManifests := []string{
		"kube-apiserver.yaml",
		"kube-controller-manager.yaml",
		"kube-scheduler.yaml",
	}
	if !equalStrings(manifests, wantManifests) {
		t.Fatalf("ControlPlaneManifests = %#v", manifests)
	}

	manifests[0] = "mutated"

	if ControlPlaneManifests()[0] != "kube-apiserver.yaml" {
		t.Fatal("ControlPlaneManifests returned shared backing slice")
	}

	if EtcdHealthScript != "nsenter -t $(pgrep -x etcd | head -1) -m -- "+
		"/usr/local/bin/etcdctl --endpoints https://127.0.0.1:2379 "+
		"--cacert /etc/kubernetes/pki/etcd/ca.crt "+
		"--cert /etc/kubernetes/pki/etcd/server.crt "+
		"--key /etc/kubernetes/pki/etcd/server.key endpoint health" {
		t.Fatalf("EtcdHealthScript = %q", EtcdHealthScript)
	}
}

func TestHostRestoreSpecBindsSnapshotAndDataDirectory(t *testing.T) {
	fixture := newTestFixture(t)
	_, metadata := writeSnapshot(t, fixture.layout, testID, true)

	snapshot := "/host/snap/etcd.db"
	data := "/host/data"
	peerURL := RecreatedPeerURL(testRecreatedIP)
	spec := RecreateRestoreSpec(testPodman, snapshot, data, metadata, peerURL)

	wantArgs := []string{
		"run",
		"--rm",
		"-v",
		snapshot + ":/snapshot/etcd.db:ro",
		"-v",
		data + ":" + ContainerDataDir,
		"--entrypoint",
		"/usr/local/bin/etcdutl",
		EtcdUTLImage,
		testSnapshotVerb,
		testRestoreVerb,
		"/snapshot/etcd.db",
		"--data-dir",
		ContainerDataDir,
		"--name",
		testMember,
		testInitialClusterFlag,
		testMember + "=" + peerURL,
		testPeerURLsFlag,
		peerURL,
		"--initial-cluster-token",
		RestoreClusterToken,
	}

	if spec.Program != testPodman || !equalStrings(spec.Args, wantArgs) {
		t.Fatalf("RecreateRestoreSpec = %q %#v, want %#v", spec.Program, spec.Args, wantArgs)
	}

	joined := spec.String()
	for _, unexpected := range []string{
		"etcdutl snapshot restore",
		"--data-dir " + data,
	} {
		if strings.Contains(joined, unexpected) {
			t.Fatalf("RecreateRestoreSpec unexpectedly contains %q: %s", unexpected, joined)
		}
	}

	if !strings.Contains(joined, EtcdUTLImage+" snapshot restore") {
		t.Fatalf("RecreateRestoreSpec missing entrypoint verb: %s", joined)
	}
}

func TestKubeconfigScriptAndRepoint(t *testing.T) {
	if got := KubeconfigScript(); got != "cat /etc/kubernetes/super-admin.conf" {
		t.Fatalf("KubeconfigScript = %q", got)
	}

	got := RepointKubeconfig(testKubeconfigDoc, testRecreatedIP)

	want := "apiVersion: v1\nclusters:\n- cluster:\n    " + testServerLine + "\n"
	if got != want {
		t.Fatalf("RepointKubeconfig = %q, want %q", got, want)
	}

	crlf := "apiVersion: v1\r\n  server: https://10.89.0.3:6443\r\nother: value\r\n"

	wantCRLF := "apiVersion: v1\n    " + testServerLine + "\nother: value\n"
	if got := RepointKubeconfig(crlf, testRecreatedIP); got != wantCRLF {
		t.Fatalf("RepointKubeconfig CRLF = %q, want %q", got, wantCRLF)
	}

	if got := RepointKubeconfig("", testRecreatedIP); got != "\n" {
		t.Fatalf("RepointKubeconfig empty = %q", got)
	}
}

func TestAPIWaitScript(t *testing.T) {
	script := APIWaitScript(60, 5)
	want := "i=0; while [ \"$i\" -lt 12 ]; do " +
		"if out=$(KUBECONFIG=/etc/kubernetes/super-admin.conf " +
		"kubectl --kubeconfig=/etc/kubernetes/super-admin.conf get --raw /healthz 2>/dev/null); " +
		"then printf '%s\\n' \"$out\"; exit 0; fi; " +
		"i=$((i+1)); sleep 5; done; " +
		"echo 'the recreated apiserver did not answer /healthz in time' >&2; exit 1"

	if script != want {
		t.Fatalf("APIWaitScript =\n%q\nwant\n%q", script, want)
	}

	zeroInterval := APIWaitScript(10, 0)
	if !strings.Contains(zeroInterval, `while [ "$i" -lt 10 ]`) ||
		!strings.Contains(zeroInterval, "sleep 0; done") {
		t.Fatalf("APIWaitScript zero interval = %q", zeroInterval)
	}

	zeroTimeout := APIWaitScript(0, 5)
	if !strings.Contains(zeroTimeout, `while [ "$i" -lt 0 ]`) {
		t.Fatalf("APIWaitScript zero timeout = %q", zeroTimeout)
	}
}

func TestRecreateKindConfigExact(t *testing.T) {
	got := RecreateKindConfig("/state/overlay/recreate")
	want := "# Generated by k8labs snapshot restore --path kind-recreate.\n" +
		"# Recreate the cluster from this file only when the original kind.yaml is\n" +
		"# not available; the restore replaces the node's PKI afterwards either way.\n" +
		"kind: Cluster\n" +
		"apiVersion: kind.x-k8s.io/v1alpha4\n" +
		"name: k8labs-mgmt\n" +
		"nodes:\n" +
		"  - role: control-plane\n" +
		"    extraMounts:\n" +
		"      - hostPath: /state/overlay/recreate\n" +
		"        containerPath: /var/lib/k8labs\n" +
		"        propagation: None\n" +
		"        readOnly: false\n"

	if got != want {
		t.Fatalf("RecreateKindConfig =\n%q\nwant\n%q", got, want)
	}
}

func TestOperatorNotesAndLimitationText(t *testing.T) {
	if !strings.Contains(KindRecreateLimitation, testKindPKI) ||
		!strings.Contains(KindRecreateLimitation, "etcd-restore-procedure.md") ||
		!strings.Contains(KindRecreateLimitation, "x509: certificate signed by unknown authority") {
		t.Fatalf("KindRecreateLimitation = %q", KindRecreateLimitation)
	}

	if !strings.Contains(PostRestoreEtcdNote, "keyspace is restored") ||
		!strings.Contains(PostRestoreEtcdNote, "k8s-app=kindnet,k8s-app=kube-proxy") {
		t.Fatalf("PostRestoreEtcdNote = %q", PostRestoreEtcdNote)
	}

	if !strings.Contains(PostRestoreKindRecreateNote, "Kind control-plane PKI") ||
		!strings.Contains(PostRestoreKindRecreateNote, "local-path") {
		t.Fatalf("PostRestoreKindRecreateNote = %q", PostRestoreKindRecreateNote)
	}

	if !strings.Contains(RecreatePostSteps, "stop kubelet") ||
		!strings.Contains(RecreatePostSteps, "wait for the apiserver") {
		t.Fatalf("RecreatePostSteps = %q", RecreatePostSteps)
	}

	if PostRestoreNote == PostRestoreEtcdNote || !strings.Contains(PostRestoreNote, "scheduled before") {
		t.Fatalf("PostRestoreNote = %q", PostRestoreNote)
	}
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}

	return false
}

func equalStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}

	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}

	return true
}
