package main

import (
	"os"
	"strings"
	"testing"
)

func TestManifestAndIsolation(t *testing.T) {
	b, err := os.ReadFile("../../research/linux-sched/observers/observer-daemonset.yaml")
	if err != nil {
		t.Fatal(err)
	}

	src := string(b)
	if err = validate(b, false); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ from, to string }{
		{"hostPID: true", "hostPID: false"}, {"hostNetwork: false", "hostNetwork: true"}, {"hostIPC: false", "hostIPC: true"}, {"automountServiceAccountToken: false", "automountServiceAccountToken: true"}, {"linux-sched/research: observer", "linux-sched/research: unrelated"}, {"- BPF", "- MISSING"}, {"- SYS_ADMIN", "- MISSING"}, {"path: /sys/kernel/btf", "path: /etc"}, {"mountPath: /sys/kernel/btf\n              readOnly: true", "mountPath: /sys/kernel/btf\n              readOnly: false"}, {"securityContext:\n            capabilities:", "securityContext:\n            privileged: true\n            capabilities:"}, {"type: DirectoryOrCreate\n        # Baked", "type: DirectoryOrCreate\n            type: Directory\n        # Baked"},
	} {
		if !strings.Contains(src, tc.from) {
			t.Fatalf("missing fixture %q", tc.from)
		}

		bad := strings.Replace(src, tc.from, tc.to, 1)
		if err := validate([]byte(bad), false); err == nil {
			t.Errorf("accepted %s", tc.to)
		}
	}

	for _, kind := range []string{"initContainers", "ephemeralContainers"} {
		addition := "      " + kind + ":\n        - name: bad\n          image: example\n          securityContext:\n            privileged: true\n      containers:\n"
		if err := validate([]byte(strings.Replace(src, "      containers:\n", addition, 1)), false); err == nil {
			t.Errorf("accepted privileged %s", kind)
		}
	}

	if err := validate([]byte(strings.Replace(src, "mountPath: /sys/kernel/tracing", "mountPath: /", 1)), false); err == nil {
		t.Error("accepted host root mount")
	}

	if err := validate([]byte(strings.Replace(src, "hostNetwork: false", "hostNetwork: true", 1)), true); err != nil {
		t.Fatal(err)
	}
}
