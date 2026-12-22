package create

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCaptureWritesOneTarInNodeAndCopiesItOut(t *testing.T) {
	capture := CaptureArchiveSpec("podman", "k8labs-mgmt-control-plane", NodeArchivePath)
	want := []string{
		testPodman,
		commandExec,
		"k8labs-mgmt-control-plane",
		"sh",
		"-c",
		"tar -C / -cf /tmp/k8labs-kind-pki.tar etc/kubernetes var/lib/kubelet/pki",
	}

	if got := capture.Argv(); !equalStrings(got, want) {
		t.Fatalf("CaptureArchiveSpec argv = %v, want %v", got, want)
	}

	copyOut := CopyOutArchiveSpec(
		"podman",
		"k8labs-mgmt-control-plane",
		NodeArchivePath,
		"/state/kind-pki.tar",
	)
	want = []string{
		testPodman,
		"cp",
		"k8labs-mgmt-control-plane:/tmp/k8labs-kind-pki.tar",
		"/state/kind-pki.tar",
	}

	if got := copyOut.Argv(); !equalStrings(got, want) {
		t.Fatalf("CopyOutArchiveSpec argv = %v, want %v", got, want)
	}
}

func TestInstallScriptValidatesBeforeReplacing(t *testing.T) {
	script := InstallArchiveScript()

	check := strings.Index(script, "test -f /tmp/k8labs-kind-pki/etc/kubernetes/pki/ca.crt")
	replace := strings.Index(script, "(cd /etc/kubernetes && tar --extract --file=- -C .)")

	if check < 0 || replace < 0 || check >= replace {
		t.Fatalf("staged tree must be checked before replacing: %s", script)
	}

	required := []string{
		"test -f /tmp/k8labs-kind-pki/etc/kubernetes/manifests/etcd.yaml",
		"mkdir -p /var/lib/kubelet/pki",
		"mkdir -p /etc/kubernetes;",
		"(cd /var/lib/kubelet/pki && tar --extract --file=- -C .)",
	}
	for _, needle := range required {
		if !strings.Contains(script, needle) {
			t.Errorf("install script missing %q: %s", needle, script)
		}
	}

	if !strings.HasSuffix(script, "rm -rf /tmp/k8labs-kind-pki") {
		t.Fatalf("install script does not clean staging: %s", script)
	}
}

func TestRepinRewritesEveryCarrierOfOldAddress(t *testing.T) {
	script := RepinScript("10.89.0.3", "10.89.0.42")

	if !strings.HasPrefix(script, "set -e; sed -i 's/10.89.0.3/10.89.0.42/g'") {
		t.Fatalf("repin script prefix = %s", script)
	}

	if !strings.Contains(script, "patch endpoints kubernetes          --type=merge") {
		t.Fatalf("repin script missing endpoint patch with historical spacing: %s", script)
	}

	if !strings.Contains(script, "10.89.0.42") {
		t.Fatalf("repin script does not name new address: %s", script)
	}

	if !strings.Contains(script, "kubeadm init phase certs apiserver") ||
		!strings.Contains(script, "openssl x509 -in /etc/kubernetes/pki/apiserver.crt -noout -checkip 10.89.0.42") {
		t.Fatalf("repin must reissue and verify the serving certificate: %s", script)
	}

	parts := strings.SplitN(script, "patch endpoints kubernetes", 2)
	if len(parts) != 2 {
		t.Fatalf("repin script has no endpoint patch: %s", script)
	}

	if strings.Contains(parts[1], "10.89.0.3") {
		t.Fatalf("endpoint patch keeps old address: %s", parts[1])
	}

	for _, path := range repinPaths() {
		if !strings.Contains(script, path) {
			t.Errorf("repin script does not rewrite %s: %s", path, script)
		}
	}
}

func TestEndpointPatchTargetsAPIEndpoint(t *testing.T) {
	script := EndpointPatchScript("10.89.0.42")

	for _, needle := range []string{
		"KUBECONFIG=/etc/kubernetes/super-admin.conf",
		"-n default patch endpoints kubernetes",
		`{"addresses":[{"ip":"10.89.0.42"}],"ports":[{"name":"https","port":6443,"protocol":"TCP"}]}`,
		"2>&1 | tail -1",
	} {
		if !strings.Contains(script, needle) {
			t.Errorf("endpoint patch missing %q: %s", needle, script)
		}
	}
}

func TestKubeletCredentialScriptRunsKubeadmAgainstArchivedCA(t *testing.T) {
	script := KubeletCredentialScript()

	required := []string{
		"rm -f /etc/kubernetes/kubelet.conf /var/lib/kubelet/pki/kubelet-client-*",
		"KUBECONFIG=/etc/kubernetes/super-admin.conf kubeadm init phase kubeconfig kubelet --config /kind/kubeadm.conf",
	}
	for _, needle := range required {
		if !strings.Contains(script, needle) {
			t.Errorf("kubelet script missing %q: %s", needle, script)
		}
	}
}

func TestControlPlaneScriptsStopAndStartKubelet(t *testing.T) {
	stop := StopControlPlaneScript()
	for _, process := range []string{
		"systemctl stop kubelet",
		"pkill -9 -x etcd",
		"pkill -9 -x kube-apiserver",
		"pkill -9 -x kube-controller",
		"pkill -9 -x kube-scheduler",
	} {
		if !strings.Contains(stop, process) {
			t.Errorf("stop script missing %q: %s", process, stop)
		}
	}

	if got := StartControlPlaneScript(); got != "systemctl start kubelet" {
		t.Fatalf("StartControlPlaneScript = %q", got)
	}

	if script := APIReadyScript(); !strings.Contains(script, "get --raw /healthz") {
		t.Fatalf("APIReadyScript = %q", script)
	}
}

func TestNodeAddressIsReadFromIPOutput(t *testing.T) {
	document := "2: eth0@if25: <BROADCAST,MULTICAST,UP,LOWER_UP> mtu 65520 qdisc noqueue " +
		"state UP group default qlen 1000\n" +
		"    inet 10.89.0.26/24 brd 10.89.0.255 scope global eth0\n"

	if got, ok := ParseNodeIP(document); !ok || got != "10.89.0.26" {
		t.Fatalf("ParseNodeIP = %q, %v", got, ok)
	}

	if got, ok := ParseNodeIP("no addresses here"); ok || got != "" {
		t.Fatalf("ParseNodeIP absent = %q, %v", got, ok)
	}

	if got, ok := ParseNodeIP("inet fc00::1/64"); ok || got != "" {
		t.Fatalf("ParseNodeIP IPv6 = %q, %v", got, ok)
	}

	if got, ok := ParseNodeIP("inet 999.1.2.3/24"); ok || got != "" {
		t.Fatalf("ParseNodeIP invalid = %q, %v", got, ok)
	}
}

func TestArchivedAddressIsReadFromAPIServerManifest(t *testing.T) {
	document := "    kubeadm.kubernetes.io/kube-apiserver.advertise-address.endpoint: 10.89.0.3:6443\n" +
		"    - --advertise-address=10.89.0.3\n"

	if got, ok := ParseArchivedIP(document); !ok || got != "10.89.0.3" {
		t.Fatalf("ParseArchivedIP = %q, %v", got, ok)
	}

	if got, ok := ParseArchivedIP("- --advertise-address=not-an-address"); ok || got != "" {
		t.Fatalf("ParseArchivedIP invalid = %q, %v", got, ok)
	}

	if got, ok := ParseArchivedIP("nothing"); ok || got != "" {
		t.Fatalf("ParseArchivedIP absent = %q, %v", got, ok)
	}
}

func TestEmptyArchiveIsRefused(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, KindPKIFile)

	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := CheckArchive(path)
	requireErrorContains(t, err, "empty")

	if err = os.WriteFile(path, []byte("bytes"), 0o600); err != nil {
		t.Fatal(err)
	}

	size, err := CheckArchive(path)
	if err != nil || size != 5 {
		t.Fatalf("CheckArchive = %d, %v", size, err)
	}

	_, err = CheckArchive(filepath.Join(directory, "missing"))
	requireErrorContains(t, err, "missing")
}

func TestKindPKIArchiveValidateRejectsMalformedRecord(t *testing.T) {
	archive := KindPKIArchive{
		File:   KindPKIFile,
		NodeIP: testNodeIP,
		Paths:  ArchivedPaths(),
		Size:   1,
		SHA256: strings.Repeat("a", 64),
	}
	if err := archive.Validate(); err != nil {
		t.Fatal(err)
	}

	archive.Paths = nil
	if err := archive.Validate(); err == nil || !strings.Contains(err.Error(), "paths") {
		t.Fatalf("Validate missing paths = %v", err)
	}

	archive.Paths = ArchivedPaths()

	archive.SHA256 = "bad"
	if err := archive.Validate(); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("Validate bad digest = %v", err)
	}

	archive.File = ""
	if err := archive.Validate(); err == nil || !strings.Contains(err.Error(), "file") {
		t.Fatalf("Validate missing file = %v", err)
	}
}
