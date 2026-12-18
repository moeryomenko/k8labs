package hostcli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

type fakeProbes struct {
	calls   int
	agent   AgentReport
	network NetworkReport
}

func (f *fakeProbes) Agent(context.Context, Options) (AgentReport, error) {
	f.calls++
	return f.agent, nil
}
func (f *fakeProbes) Network(context.Context, Options) (NetworkReport, error) {
	f.calls++
	return f.network, nil
}
func (f *fakeProbes) Logs(_ context.Context, _ Options, n int) ([]byte, error) {
	f.calls++
	if n != 12 {
		return nil, errors.New("bad line count")
	}
	return []byte("line\n"), nil
}
func execute(t *testing.T, p Probes, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	root := &cobra.Command{Use: "k8labs", SilenceErrors: true, SilenceUsage: true}
	root.SetOut(&out)
	root.SetErr(&out)
	root.PersistentFlags().Bool("dry-run", false, "")
	root.PersistentFlags().Bool("json", false, "")
	root.PersistentFlags().Bool("quiet", false, "")
	root.PersistentFlags().String("config", "", "")
	root.PersistentFlags().String("cluster", "", "")
	RegisterWith(root, p)
	root.SetArgs(args)
	err := root.Execute()
	return out.String(), err
}
func TestAgentTextJSONAndHealth(t *testing.T) {
	unit := "/unit"
	p := &fakeProbes{agent: AgentReport{Healthy: true, Address: "10.0.0.1", Active: true, Certificate: true, Manifest: true, Unit: &unit, Problems: []string{}}}
	out, err := execute(t, p, "agent", "status")
	want := "HostAgent: healthy at 10.0.0.1\n  service: active\n  TLS inputs: present\n  artifact manifest: present\n  unit: /unit\n"
	if err != nil || out != want {
		t.Fatalf("out=%q err=%v", out, err)
	}
	out, err = execute(t, p, "agent", "status", "--output", "json")
	if err != nil || !strings.Contains(out, `"healthy": true`) || !strings.Contains(out, `"problems": []`) {
		t.Fatalf("out=%q err=%v", out, err)
	}
	p.agent.Healthy = false
	p.agent.Problems = []string{"not ready"}
	out, err = execute(t, p, "agent", "health")
	if err == nil || !strings.Contains(out, "  - not ready\n") {
		t.Fatalf("out=%q err=%v", out, err)
	}
}
func TestNetworkTextAndDryRun(t *testing.T) {
	p := &fakeProbes{network: NetworkReport{Bridge: "br0", Present: true, Gateway: "10.0.0.1/24", NAT: true, Attached: []string{"v0", "v1"}, K8netdUnit: "k8netd.service", K8netdActive: true}}
	out, err := execute(t, p, "network", "status")
	want := "bridge br0: present with gateway 10.0.0.1/24\nNAT rules: loaded\nattached interfaces: v0, v1\nk8netd k8netd.service: active\n"
	if err != nil || out != want {
		t.Fatalf("out=%q err=%v", out, err)
	}
	before := p.calls
	out, err = execute(t, p, "--dry-run", "network", "setup")
	if err != nil || !strings.Contains(out, "dry-run") || p.calls != before {
		t.Fatalf("out=%q calls=%d err=%v", out, p.calls, err)
	}
	if _, err = execute(t, p, "network", "setup"); err == nil {
		t.Fatal("unsupported mutation accepted")
	}
	out, err = execute(t, p, "agent", "logs", "-n", "12")
	if err != nil || out != "line\n" {
		t.Fatalf("out=%q err=%v", out, err)
	}
	if _, err = execute(t, p, "agent", "logs", "--follow"); err == nil {
		t.Fatal("unsupported streaming silently accepted")
	}
}

func TestDryRunDoesNotCallAnyProbe(t *testing.T) {
	p := &fakeProbes{}
	for _, args := range [][]string{{"--dry-run", "agent", "status"}, {"--dry-run", "agent", "health", "--timeout", "1"}, {"--dry-run", "agent", "logs", "-f"}, {"--dry-run", "network", "status"}, {"--dry-run", "agent", "install"}} {
		if _, err := execute(t, p, args...); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	if p.calls != 0 {
		t.Fatalf("dry-run invoked %d probes", p.calls)
	}
}

func TestAgentStartReinstallAndNetworkTeardownFailClosed(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("XDG_STATE_HOME", home)
	p := &fakeProbes{}
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"agent reinstall", []string{"agent", "start", "--reinstall"}, "dry-run: agent start (no changes)\n"},
		{"network teardown", []string{"network", "teardown"}, "dry-run: network teardown (no changes)\n"},
		{"forced network teardown", []string{"network", "teardown", "--force"}, "dry-run: network teardown (no changes)\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := execute(t, p, append([]string{"--dry-run"}, tc.args...)...)
			if err != nil || out != tc.want {
				t.Fatalf("dry run: %q, %v", out, err)
			}
			out, err = execute(t, p, tc.args...)
			if err == nil || !strings.Contains(err.Error(), "not yet supported") || out != "" {
				t.Fatalf("live command: %q, %v", out, err)
			}
		})
	}
	if p.calls != 0 {
		t.Fatalf("invoked %d probes", p.calls)
	}
	entries, err := os.ReadDir(home)
	if err != nil || len(entries) != 0 {
		t.Fatalf("wrote into home: %v, %v", entries, err)
	}
}

type deadlineProbes struct {
	fakeProbes
	seen bool
}

func (p *deadlineProbes) Agent(ctx context.Context, _ Options) (AgentReport, error) {
	deadline, ok := ctx.Deadline()
	p.seen = ok && time.Until(deadline) <= time.Second
	return AgentReport{Healthy: true, Problems: []string{}}, nil
}
func TestHealthTimeoutAndTableFlag(t *testing.T) {
	p := &deadlineProbes{}
	if _, err := execute(t, p, "agent", "health", "--timeout", "1"); err != nil || !p.seen {
		t.Fatalf("deadline=%v err=%v", p.seen, err)
	}
	if _, err := execute(t, p, "agent", "status", "--output", "table"); err != nil {
		t.Fatal(err)
	}
	if _, err := execute(t, p, "agent", "status", "--output", "text"); err == nil {
		t.Fatal("unsupported output accepted")
	}
}
func TestTimingCallbackOnError(t *testing.T) {
	p := &fakeProbes{agent: AgentReport{Healthy: false, Problems: []string{"not ready"}}}
	root := &cobra.Command{Use: "k8labs", SilenceErrors: true, SilenceUsage: true}
	root.SetOut(&bytes.Buffer{})
	var op string
	register(root, p, func(_ *cobra.Command, name string, _ time.Time) { op = name })
	root.SetArgs([]string{"agent", "health"})
	if err := root.Execute(); err == nil || !strings.HasPrefix(err.Error(), "agent error: ") {
		t.Fatalf("err=%v", err)
	}
	if op != "agent health" {
		t.Fatalf("timing operation %q", op)
	}
}

func TestPreviewRejectsExplicitUnknownAndEmptyCluster(t *testing.T) {
	configPath, err := filepath.Abs("../../k8labs.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, selection := range []string{"missing", ""} {
		for _, args := range [][]string{{"agent", "status"}, {"agent", "health"}, {"agent", "logs"}, {"agent", "install"}, {"agent", "start"}, {"network", "status"}, {"network", "setup"}, {"network", "teardown"}, {"image", "build"}} {
			root := &cobra.Command{Use: "k8labs", SilenceErrors: true, SilenceUsage: true}
			root.PersistentFlags().Bool("dry-run", false, "")
			root.PersistentFlags().String("config", configPath, "")
			root.PersistentFlags().String("cluster", "", "")
			var out bytes.Buffer
			root.SetOut(&out)
			probes := &fakeProbes{}
			RegisterWith(root, probes)
			RegisterImage(root)
			root.SetArgs(append([]string{"--dry-run", "--cluster", selection}, args...))
			if err := root.Execute(); err == nil {
				t.Fatalf("accepted cluster %q for %v", selection, args)
			}
			if probes.calls != 0 || out.Len() != 0 {
				t.Fatalf("preview observed or printed for %q %v", selection, args)
			}
		}
	}
}

func TestJSONPreviewIsRejectedWithoutObservations(t *testing.T) {
	for _, args := range [][]string{{"agent", "status"}, {"agent", "start"}, {"network", "status"}, {"network", "status", "--output", "json"}, {"agent", "status", "--output", "json"}, {"network", "teardown"}, {"image", "build"}} {
		root := &cobra.Command{Use: "k8labs", SilenceErrors: true, SilenceUsage: true}
		root.PersistentFlags().Bool("dry-run", false, "")
		root.PersistentFlags().Bool("json", false, "")
		var out bytes.Buffer
		root.SetOut(&out)
		p := &fakeProbes{}
		RegisterWith(root, p)
		RegisterImage(root)
		root.SetArgs(append([]string{"--json", "--dry-run"}, args...))
		err := root.Execute()
		if err == nil || err.Error() != "JSON preview unavailable" || p.calls != 0 || out.Len() != 0 {
			t.Fatalf("args=%v err=%v calls=%d output=%q", args, err, p.calls, out.String())
		}
	}
}
