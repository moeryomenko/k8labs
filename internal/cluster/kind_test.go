package cluster

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/config"
)

type kindRunner struct {
	argv     [][]string
	options  []CommandOptions
	stdout   map[string]string
	failing  map[string]string
	exitCode int
}

func newKindRunner() *kindRunner {
	return &kindRunner{
		stdout:   map[string]string{},
		failing:  map[string]string{},
		exitCode: 1,
	}
}

func (r *kindRunner) withStdout(key, output string) *kindRunner {
	r.stdout[key] = output

	return r
}

func (r *kindRunner) failingWith(key, output string) *kindRunner {
	r.failing[key] = output

	return r
}

func (r *kindRunner) Run(
	_ context.Context,
	spec CommandSpec,
	options CommandOptions,
) (string, error) {
	r.argv = append(r.argv, spec.Argv())
	r.options = append(r.options, options)

	arguments := strings.Join(spec.Args, " ")
	for key, output := range r.failing {
		if strings.Contains(arguments, key) {
			return "", &ExitError{Command: spec.String(), Code: r.exitCode, Output: output}
		}
	}

	for key, output := range r.stdout {
		if strings.Contains(arguments, key) {
			return output, nil
		}
	}

	return "", nil
}

func (r *kindRunner) commands() []string {
	commands := make([]string, 0, len(r.argv))
	for _, argv := range r.argv {
		commands = append(commands, strings.Join(argv, " "))
	}

	return commands
}

const kindTestManagement = "k8labs-mgmt"

func kindFixtures() Tools {
	return Tools{
		Kind:         "/usr/bin/kind",
		Kubectl:      "/usr/bin/kubectl",
		Podman:       "/usr/bin/podman",
		Management:   kindTestManagement,
		Context:      testLoopbackContext,
		Timeout:      600 * time.Second,
		KindReady:    300 * time.Second,
		CAPIReady:    300 * time.Second,
		ClusterReady: 1800 * time.Second,
		NodesReady:   600 * time.Second,
	}
}

func TestKindListingDetectsManagementCluster(t *testing.T) {
	if !ListingContains("k8labs-mgmt\n", kindTestManagement) {
		t.Fatal("missing exact cluster")
	}

	if !ListingContains("  k8labs-mgmt  \nother\n", kindTestManagement) {
		t.Fatal("trimmed cluster not found")
	}

	if ListingContains("k8labs-mgmt-2\n", kindTestManagement) {
		t.Fatal("prefix matched another cluster")
	}

	if ListingContains("", kindTestManagement) {
		t.Fatal("empty listing matched")
	}
}

func TestKindNodeDiscoveryUsesListedContainer(t *testing.T) {
	node, err := FirstNode("10.89.0.7\n", kindTestManagement)
	if err != nil || node != "10.89.0.7" {
		t.Fatalf("node=%q err=%v", node, err)
	}

	if count := CountNodes("a\n\nb\n"); count != 2 {
		t.Fatalf("count=%d", count)
	}

	if _, err := FirstNode("\n", kindTestManagement); err == nil ||
		!strings.Contains(err.Error(), "reports no node containers") {
		t.Fatalf("missing node err=%v", err)
	}
}

func TestKindCreateSkipsExistingClusterAndListsNodes(t *testing.T) {
	runner := newKindRunner().
		withStdout("get clusters", "k8labs-mgmt\n").
		withStdout("get nodes", "k8labs-mgmt-control-plane\n")

	report, err := CreateKind(context.Background(), runner, kindFixtures(), KindCreate{
		Name: kindTestManagement, Config: "kind.yaml",
	})
	if err != nil || !report.Reused ||
		!reflect.DeepEqual(report.Nodes, []string{"k8labs-mgmt-control-plane"}) {
		t.Fatalf("report=%+v err=%v", report, err)
	}

	commands := runner.commands()
	if len(commands) != 2 ||
		strings.Contains(strings.Join(commands, "\n"), "create cluster") ||
		!strings.HasPrefix(commands[0], "/usr/bin/kind get clusters") ||
		commands[1] != "/usr/bin/kind get nodes --name k8labs-mgmt" {
		t.Fatalf("commands=%v", commands)
	}
}

func TestKindCreateRunsFromConfiguredFile(t *testing.T) {
	runner := newKindRunner().
		withStdout("get clusters", "other\n").
		withStdout("get nodes", "k8labs-mgmt-control-plane\n")

	report, err := CreateKind(context.Background(), runner, kindFixtures(), KindCreate{
		Name: kindTestManagement, Config: "/repo/kind.yaml",
	})
	if err != nil || report.Reused {
		t.Fatalf("report=%+v err=%v", report, err)
	}

	commands := runner.commands()
	if len(commands) != 3 ||
		commands[1] != "/usr/bin/kind create cluster --name k8labs-mgmt --config /repo/kind.yaml" {
		t.Fatalf("commands=%v", commands)
	}

	if runner.options[1].Timeout != 360*time.Second {
		t.Fatalf("create timeout=%v", runner.options[1].Timeout)
	}
}

func TestKindCreateRefusesClusterWithoutNode(t *testing.T) {
	runner := newKindRunner()

	_, err := CreateKind(context.Background(), runner, kindFixtures(), KindCreate{
		Name: kindTestManagement, Config: "kind.yaml",
	})
	if err == nil || !strings.Contains(err.Error(), "no node containers") {
		t.Fatalf("err=%v", err)
	}
}

func TestKindCreateRefusesDifferentTargetBeforeProbing(t *testing.T) {
	runner := newKindRunner()

	_, err := CreateKind(context.Background(), runner, kindFixtures(), KindCreate{
		Name: "another-cluster",
	})
	if err == nil || len(runner.commands()) != 0 {
		t.Fatalf("commands=%v err=%v", runner.commands(), err)
	}
}

func TestKindCreateStopsAfterInventoryFailure(t *testing.T) {
	runner := newKindRunner().failingWith("get clusters", "provider failed")

	_, err := CreateKind(context.Background(), runner, kindFixtures(), KindCreate{
		Name: kindTestManagement,
	})
	if err == nil || !strings.Contains(err.Error(), "provider failed") {
		t.Fatalf("err=%v", err)
	}

	if commands := runner.commands(); len(commands) != 1 || commands[0] != "/usr/bin/kind get clusters" {
		t.Fatalf("commands=%v", commands)
	}
}

func TestKindClusterExistsTreatsFailedListingAsAbsent(t *testing.T) {
	runner := newKindRunner().failingWith("get clusters", "no provider configured")

	exists, err := ClusterExists(context.Background(), runner, kindFixtures())
	if err != nil || exists {
		t.Fatalf("exists=%v err=%v", exists, err)
	}

	runner = newKindRunner().withStdout("get clusters", "k8labs-mgmt\n")

	exists, err = ClusterExists(context.Background(), runner, kindFixtures())
	if err != nil || !exists {
		t.Fatalf("exists=%v err=%v", exists, err)
	}
}

func TestKindRunnerNonExitFailurePropagates(t *testing.T) {
	runner := &nonExitRunner{}

	if _, err := ClusterExists(context.Background(), runner, kindFixtures()); err == nil {
		t.Fatal("runner failure was treated as absent")
	}

	if _, err := APIReachable(context.Background(), runner, kindFixtures()); err == nil {
		t.Fatal("runner failure was treated as unreachable")
	}
}

type nonExitRunner struct{}

func (nonExitRunner) Run(context.Context, CommandSpec, CommandOptions) (string, error) {
	return "", errors.New("runner exploded")
}

func TestKindExportAndWaitExportsKubeconfigFirst(t *testing.T) {
	runner := newKindRunner().withStdout(
		"wait --for=condition=Ready",
		"node/k8labs-mgmt-control-plane condition met\n",
	)

	ready, err := ExportAndWait(context.Background(), runner, kindFixtures())
	if err != nil || ready != "node/k8labs-mgmt-control-plane condition met" {
		t.Fatalf("ready=%q err=%v", ready, err)
	}

	commands := runner.commands()
	if len(commands) != 2 ||
		commands[0] != "/usr/bin/kind export kubeconfig --name k8labs-mgmt" ||
		!strings.Contains(
			commands[1],
			"/usr/bin/kubectl --context kind-k8labs-mgmt wait --for=condition=Ready node --all --timeout 300s",
		) {
		t.Fatalf("commands=%v", commands)
	}

	if runner.options[1].Timeout != 360*time.Second {
		t.Fatalf("wait timeout=%v", runner.options[1].Timeout)
	}
}

func TestKindExportAndWaitNamesTimeout(t *testing.T) {
	runner := newKindRunner().failingWith("wait --for=condition=Ready", "deployment not ready")

	_, err := ExportAndWait(context.Background(), runner, kindFixtures())
	if err == nil || !strings.Contains(err.Error(), "did not report Ready within 300s") {
		t.Fatalf("err=%v", err)
	}
}

func TestKindDeleteUsesConfiguredProgram(t *testing.T) {
	runner := newKindRunner()

	if err := DeleteCluster(context.Background(), runner, kindFixtures()); err != nil {
		t.Fatal(err)
	}

	if commands := runner.commands(); len(commands) != 1 ||
		commands[0] != "/usr/bin/kind delete cluster --name k8labs-mgmt" {
		t.Fatalf("commands=%v", commands)
	}
}

func TestKindAPIReachabilityReadsClusterInfo(t *testing.T) {
	runner := newKindRunner().withStdout("cluster-info", "Kubernetes control plane")

	reachable, err := APIReachable(context.Background(), runner, kindFixtures())
	if err != nil || !reachable {
		t.Fatalf("reachable=%v err=%v", reachable, err)
	}

	runner = newKindRunner().failingWith("cluster-info", "connection refused")

	reachable, err = APIReachable(context.Background(), runner, kindFixtures())
	if err != nil || reachable {
		t.Fatalf("reachable=%v err=%v", reachable, err)
	}
}

func TestKindNodeNameReadsListing(t *testing.T) {
	runner := newKindRunner().withStdout("get nodes", "10.89.0.7\n")

	node, err := NodeName(context.Background(), runner, kindFixtures())
	if err != nil || node != "10.89.0.7" {
		t.Fatalf("node=%q err=%v", node, err)
	}
}

func TestKindPublishedAddressSplitsPodmanPortLine(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  string
		ok    bool
	}{
		{"127.0.0.1:46607", "https://127.0.0.1:46607", true},
		{"[::1]:46607", "https://::1:46607", true},
		{"", "", false},
		{"127.0.0.1:notaport", "", false},
		{"127.0.0.1:70000", "", false},
	} {
		got, ok := ParsePublished(tc.input)
		if got != tc.want || ok != tc.ok {
			t.Errorf("%q: got %q %v, want %q %v", tc.input, got, ok, tc.want, tc.ok)
		}
	}

	runner := newKindRunner().withStdout("port", "127.0.0.1:46607\n")

	published, err := PublishedAddress(
		context.Background(),
		runner,
		kindFixtures(),
		"k8labs-mgmt-control-plane",
	)
	if err != nil || published != "127.0.0.1:46607" {
		t.Fatalf("published=%q err=%v", published, err)
	}

	if commands := runner.commands(); len(commands) != 1 ||
		commands[0] != "/usr/bin/podman port k8labs-mgmt-control-plane 6443" {
		t.Fatalf("commands=%v", commands)
	}
}

func TestToolsFromConfigUsesConfiguredToolsAndTimeouts(t *testing.T) {
	c := config.Config{
		Global: config.Global{
			Tools: config.Tools{
				Kind:    "/bin/kind",
				Kubectl: "/bin/kubectl",
				Podman:  "/bin/podman",
			},
			Timeouts: config.Timeouts{
				Default:      600,
				KindReady:    300,
				CAPIReady:    301,
				ClusterReady: 1800,
				NodesReady:   601,
			},
		},
		Management: config.Management{Name: kindTestManagement},
	}

	tools := ToolsFromConfig(c)
	if tools.Kind != "/bin/kind" || tools.Kubectl != "/bin/kubectl" ||
		tools.Podman != "/bin/podman" || tools.Tar != "tar" ||
		tools.Management != kindTestManagement || tools.Context != testLoopbackContext ||
		tools.Timeout != 600*time.Second || tools.KindReady != 300*time.Second ||
		tools.CAPIReady != 301*time.Second || tools.ClusterReady != 1800*time.Second ||
		tools.NodesReady != 601*time.Second || tools.ConventionalNode() != "k8labs-mgmt-control-plane" {
		t.Fatalf("tools=%+v", tools)
	}
}
