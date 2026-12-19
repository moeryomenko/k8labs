package bootstrap

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestNetworkPolicyScopedEndpoints(t *testing.T) {
	raw, err := ManagerNetworkPolicy("10.89.0.2", hostAgentIP)
	if err != nil {
		t.Fatal(err)
	}

	var doc map[string]any
	if err = json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{"10.89.0.2/32", "169.254.1.2/32", "20000", "21000", "9444", "kube-dns"} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("missing %s", want)
		}
	}

	if _, err = ManagerNetworkPolicy("127.0.0.1", hostAgentIP); err == nil {
		t.Fatal("accepted loopback")
	}
}

func TestReleaseFilterRequiresExactlyOneAgent(t *testing.T) {
	input := "resources:\n- ../manager\n- ../agent\n- ../webhook\n"

	out, err := FilterRelease([]byte(input))
	if err != nil || strings.Contains(string(out), "../agent") || !strings.Contains(string(out), "../manager") {
		t.Fatalf("out=%s err=%v", out, err)
	}

	for _, raw := range []string{"resources: []\n", input + "- ../agent\n"} {
		if _, err = FilterRelease([]byte(raw)); err == nil {
			t.Fatal("accepted invalid release")
		}
	}
}
