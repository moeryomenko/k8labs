package livenetwork

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestLiveNetworkRequiresOptIn(t *testing.T) {
	cmd := exec.Command("bash", "run.sh")

	cmd.Env = append(os.Environ(), "K8LABS_NETWORK_LIVE=0")

	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "Set K8LABS_NETWORK_LIVE=1") {
		t.Fatalf("expected opt-in refusal: %v: %s", err, out)
	}
}
