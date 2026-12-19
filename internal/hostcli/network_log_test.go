package hostcli

import (
	"bytes"
	"regexp"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

const (
	networkLogTimestampExpression = `\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{6}Z`
	networkLogTestCluster         = "k8labs"
	networkLogTestBridge          = "k8sbr0 (192.168.124.1/24)"
	networkSelectedHumanFragment  = ` INFO network selected cluster="k8labs" bridge=k8sbr0 (192.168.124.1/24)` + "\n"
)

func loggerCommand(t *testing.T) (*cobra.Command, *bytes.Buffer) {
	t.Helper()

	var stderr bytes.Buffer

	root := &cobra.Command{Use: labName}
	root.SetErr(&stderr)
	root.PersistentFlags().Bool("quiet", false, "")
	root.PersistentFlags().Bool(jsonFormat, false, "")

	return root, &stderr
}

func TestNetworkLoggerHonorsQuietAndFormatsEvents(t *testing.T) {
	t.Run("quiet suppresses info", func(t *testing.T) {
		root, stderr := loggerCommand(t)
		if err := root.PersistentFlags().Set("quiet", "true"); err != nil {
			t.Fatal(err)
		}

		if logger := networkLogger(root); logger != nil {
			t.Fatal("quiet network logger was configured")
		}

		if stderr.Len() != 0 {
			t.Fatalf("quiet wrote %q", stderr.String())
		}
	})

	t.Run("human line matches legacy", func(t *testing.T) {
		root, stderr := loggerCommand(t)

		logger := networkLogger(root)
		if logger == nil {
			t.Fatal("missing human network logger")
		}

		logger(networkLogTestCluster, networkLogTestBridge)

		pattern := regexp.MustCompile(
			`^` + networkLogTimestampExpression + `  INFO network selected cluster="` +
				regexp.QuoteMeta(networkLogTestCluster) + `" bridge=` +
				regexp.QuoteMeta(networkLogTestBridge) + `\n$`,
		)
		if got := stderr.String(); !pattern.MatchString(got) {
			t.Fatalf("human log = %q", got)
		}
	})

	t.Run("json event preserves field order", func(t *testing.T) {
		root, stderr := loggerCommand(t)
		if err := root.PersistentFlags().Set(jsonFormat, "true"); err != nil {
			t.Fatal(err)
		}

		logger := networkLogger(root)
		if logger == nil {
			t.Fatal("missing JSON network logger")
		}

		logger(networkLogTestCluster, networkLogTestBridge)

		pattern := regexp.MustCompile(
			`^\{"timestamp":"` + networkLogTimestampExpression +
				`","level":"INFO","fields":\{"message":"network selected","cluster":"` +
				regexp.QuoteMeta(networkLogTestCluster) + `","bridge":"` +
				regexp.QuoteMeta(networkLogTestBridge) + `"\},"target":"k8labs::network"\}\n$`,
		)
		if got := stderr.String(); !pattern.MatchString(got) {
			t.Fatalf("JSON log = %q", got)
		}

		if strings.Contains(stderr.String(), "%!") {
			t.Fatalf("malformed format in log %q", stderr.String())
		}
	})
}
