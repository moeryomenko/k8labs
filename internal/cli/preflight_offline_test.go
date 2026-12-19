package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestOfflinePreflightRefusesBeforePlanOrKubeconfigReads(t *testing.T) {
	for _, args := range [][]string{{"--offline", commandExperiment, commandPreflight}, {"--offline", commandExperiment, commandPreflight, planFlag, "/not-present", "--kubeconfig", "/not-present", "--context", "c", "--cluster-uid", "u", workerFlag, "a=1", workerFlag, "b=2", workerFlag, "c=3"}} {
		var out, stderr bytes.Buffer

		root := New(&out, &stderr)
		root.SetArgs(args)

		err := root.Execute()
		if err == nil || !strings.Contains(err.Error(), "--offline") || out.Len() != 0 {
			t.Fatalf("args=%v err=%v out=%q stderr=%q", args, err, out.String(), stderr.String())
		}
	}
}
