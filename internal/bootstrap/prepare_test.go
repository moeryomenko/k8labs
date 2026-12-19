package bootstrap

import (
	"strings"
	"testing"
)

func validInputs(t *testing.T) Inputs {
	t.Helper()

	return Inputs{
		CoreComponents:     []byte("args: [ClusterTopology=false]\n"),
		ProviderDeployment: []byte(deploymentFixture),
		ProviderWebhooks:   []byte(webhookFixture),
		ProviderRelease:    []byte("resources:\n- ../agent\n- ../manager\n"),
		Corefile:           ".:53 {\n    errors\n    forward . /etc/resolv.conf\n}\n",
		HostEndpoint:       hostAgentIP,
		ProviderImage:      "example/provider@sha256:" + strings.Repeat("a", 64),
		Material:           credentialsFixture(t),
	}
}

func TestPrepareRendersBootstrapOnlyAfterAllInputsValidate(t *testing.T) {
	in := validInputs(t)

	result, err := Prepare(in)
	if err != nil {
		t.Fatal(err)
	}

	if len(result.Secrets) != 4 || !strings.Contains(string(result.CoreComponents), "ClusterTopology=true") ||
		strings.Contains(
			string(result.ProviderRelease),
			"../agent",
		) || !strings.Contains(result.Corefile, "host.containers.internal") ||
		!strings.Contains(string(result.ProviderDeployment), "--agent-address=") || len(result.NetworkPolicy) == 0 {
		t.Fatal("incomplete rendered plan")
	}

	in.ProviderRelease = []byte("resources:\n- ../manager\n")

	result, err = Prepare(in)
	if err == nil || len(result.Secrets) != 0 || len(result.CoreComponents) != 0 {
		t.Fatal("invalid release returned a partial plan")
	}
}
