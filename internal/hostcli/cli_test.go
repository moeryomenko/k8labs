package hostcli

import (
	"bytes"
	"context"
	"encoding/json"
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

	root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
	root.SetOut(&out)
	root.SetErr(&out)
	root.PersistentFlags().Bool("dry-run", false, "")
	root.PersistentFlags().Bool(jsonFormat, false, "")
	root.PersistentFlags().Bool("quiet", false, "")
	root.PersistentFlags().String("config", "", "")
	root.PersistentFlags().String("cluster", "", "")
	RegisterWith(root, p)
	root.SetArgs(args)
	err := root.Execute()

	return out.String(), err
}

func executeStreams(t *testing.T, p Probes, args ...string) (stdout, stderr string, runErr error) {
	t.Helper()

	var out, errOut bytes.Buffer

	root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.PersistentFlags().Bool("dry-run", false, "")
	root.PersistentFlags().Bool(jsonFormat, false, "")
	root.PersistentFlags().Bool("quiet", false, "")
	root.PersistentFlags().String("config", "", "")
	root.PersistentFlags().String("cluster", "", "")
	RegisterWith(root, p)
	root.SetArgs(args)
	runErr = root.Execute()

	return out.String(), errOut.String(), runErr
}

func TestAgentTextJSONAndHealth(t *testing.T) {
	unit := "/unit"
	p := &fakeProbes{
		agent: AgentReport{
			Healthy:     true,
			Address:     "10.0.0.1",
			Active:      true,
			Certificate: true,
			Manifest:    true,
			Unit:        &unit,
			Problems:    []string{},
		},
	}
	out, err := execute(t, p, commandAgent, commandStatus)

	want := "HostAgent: healthy at 10.0.0.1\n  service: active\n  TLS inputs: present\n  artifact manifest: present\n  unit: /unit\n"
	if err != nil || out != want {
		t.Fatalf("out=%q err=%v", out, err)
	}

	out, err = execute(t, p, commandAgent, commandStatus, outputFlagName, jsonFormat)
	if err != nil || !strings.Contains(out, `"healthy": true`) || !strings.Contains(out, `"problems": []`) {
		t.Fatalf("out=%q err=%v", out, err)
	}

	p.agent.Healthy = false
	p.agent.Problems = []string{"not ready"}

	out, err = execute(t, p, commandAgent, healthCommand)
	if err == nil || !strings.Contains(out, "  - not ready\n") {
		t.Fatalf("out=%q err=%v", out, err)
	}
}

func TestNetworkTextAndDryRun(t *testing.T) {
	p := &fakeProbes{
		network: NetworkReport{
			Bridge:       "br0",
			Present:      true,
			Gateway:      "10.0.0.1/24",
			NAT:          true,
			Attached:     []string{"v0", "v1"},
			K8netdUnit:   "k8netd.service",
			K8netdActive: true,
		},
	}
	out, err := execute(t, p, networkCommand, commandStatus)

	want := "bridge br0: present with gateway 10.0.0.1/24\nNAT rules: loaded\nattached interfaces: v0, v1\nk8netd k8netd.service: active\n"
	if err != nil || out != want {
		t.Fatalf("out=%q err=%v", out, err)
	}

	before := p.calls

	out, err = execute(t, p, dryRunFlag, networkCommand, setupCommand)
	if err != nil || !strings.Contains(out, "dry-run") || p.calls != before {
		t.Fatalf("out=%q calls=%d err=%v", out, p.calls, err)
	}

	if _, err = execute(t, p, networkCommand, setupCommand); err == nil {
		t.Fatal("unsupported mutation accepted")
	}

	out, err = execute(t, p, commandAgent, logsCommand, "-n", "12")
	if err != nil || out != "line\n" {
		t.Fatalf("out=%q err=%v", out, err)
	}

	if _, err = execute(t, p, commandAgent, logsCommand, "--follow"); err == nil {
		t.Fatal("unsupported streaming silently accepted")
	}
}

func TestDryRunDoesNotCallAnyProbe(t *testing.T) {
	p := &fakeProbes{}
	for _, args := range [][]string{{dryRunFlag, commandAgent, commandStatus}, {dryRunFlag, commandAgent, healthCommand, "--timeout", "1"}, {dryRunFlag, commandAgent, logsCommand, "-f"}, {dryRunFlag, networkCommand, commandStatus}, {dryRunFlag, commandAgent, installCommand}} {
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

	lockPath, err := filepath.Abs("../../versions.lock.yaml")
	if err != nil {
		t.Fatal(err)
	}

	source, err := os.ReadFile("../../k8labs.yaml")
	if err != nil {
		t.Fatal(err)
	}

	config := filepath.Join(t.TempDir(), "k8labs.yaml")
	body := strings.Replace(string(source), "lock_file: versions.lock.yaml", "lock_file: "+lockPath, 1)

	if err = os.WriteFile(config, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	p := &fakeProbes{}

	for _, tc := range []struct {
		name         string
		args         []string
		dryRun       string
		liveWant     string
		selectionLog bool
	}{
		{
			// Reinstall follows the legacy order: the read-only cache preflight
			// runs before settings checks, then dispatch still gates the mutation.
			name:     "agent reinstall",
			args:     []string{commandAgent, commandStart, "--reinstall"},
			dryRun:   "dry-run: agent start (no changes)\n",
			liveWant: "agent error: verified management cache required",
		},
		{
			name:         "network teardown",
			args:         []string{networkCommand, commandTeardown},
			dryRun:       "dry-run: network teardown (no changes)\n",
			liveWant:     networkTeardownGated,
			selectionLog: true,
		},
		{
			name:         "forced network teardown",
			args:         []string{networkCommand, commandTeardown, forceFlagName},
			dryRun:       "dry-run: network teardown (no changes)\n",
			liveWant:     networkTeardownGated,
			selectionLog: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := execute(t, p, append([]string{dryRunFlag, configFlagName, config}, tc.args...)...)
			if err != nil || out != tc.dryRun {
				t.Fatalf("dry run: %q, %v", out, err)
			}

			out, err = execute(t, p, append([]string{configFlagName, config}, tc.args...)...)
			if err == nil || !strings.Contains(err.Error(), tc.liveWant) {
				t.Fatalf("live command: %q, %v", out, err)
			}

			if tc.selectionLog {
				if !strings.HasSuffix(out, networkSelectedHumanFragment) || strings.Count(out, "\n") != 1 {
					t.Fatalf("live selection log: %q", out)
				}
			} else if out != "" {
				t.Fatalf("live command output: %q", out)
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
	if _, err := execute(t, p, commandAgent, healthCommand, "--timeout", "1"); err != nil || !p.seen {
		t.Fatalf("deadline=%v err=%v", p.seen, err)
	}

	if _, err := execute(t, p, commandAgent, commandStatus, outputFlagName, "table"); err != nil {
		t.Fatal(err)
	}

	if _, err := execute(t, p, commandAgent, commandStatus, outputFlagName, "text"); err == nil {
		t.Fatal("unsupported output accepted")
	}
}

func TestTimingCallbackOnError(t *testing.T) {
	p := &fakeProbes{agent: AgentReport{Healthy: false, Problems: []string{"not ready"}}}
	root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
	root.SetOut(&bytes.Buffer{})

	var op string

	register(root, p, func(_ *cobra.Command, name string, _ time.Time) { op = name })
	root.SetArgs([]string{commandAgent, healthCommand})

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

	for _, selection := range []string{missingClusterName, ""} {
		for _, args := range [][]string{{commandAgent, commandStatus}, {commandAgent, healthCommand}, {commandAgent, logsCommand}, {commandAgent, installCommand}, {commandAgent, commandStart}, {networkCommand, commandStatus}, {networkCommand, setupCommand}, {networkCommand, commandTeardown}, {commandImage, commandBuild}} {
			root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
			root.PersistentFlags().Bool("dry-run", false, "")
			root.PersistentFlags().String("config", configPath, "")
			root.PersistentFlags().String("cluster", "", "")

			var out bytes.Buffer
			root.SetOut(&out)

			probes := &fakeProbes{}
			RegisterWith(root, probes)
			RegisterImage(root)
			root.SetArgs(append([]string{dryRunFlag, clusterFlagName, selection}, args...))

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
	for _, args := range [][]string{{commandAgent, commandStatus}, {commandAgent, commandStart}, {networkCommand, commandStatus}, {networkCommand, commandStatus, outputFlagName, jsonFormat}, {commandAgent, commandStatus, outputFlagName, jsonFormat}, {networkCommand, commandTeardown}, {commandImage, commandBuild}} {
		root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
		root.PersistentFlags().Bool("dry-run", false, "")
		root.PersistentFlags().Bool(jsonFormat, false, "")

		var out bytes.Buffer
		root.SetOut(&out)

		p := &fakeProbes{}
		RegisterWith(root, p)
		RegisterImage(root)
		root.SetArgs(append([]string{jsonFlagName, dryRunFlag}, args...))

		err := root.Execute()
		if err == nil || err.Error() != "JSON preview unavailable" || p.calls != 0 || out.Len() != 0 {
			t.Fatalf("args=%v err=%v calls=%d output=%q", args, err, p.calls, out.String())
		}
	}
}

func executeWithImage(t *testing.T, p Probes, b ImageBuilder, args ...string) (string, error) {
	t.Helper()

	var out bytes.Buffer

	root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
	root.SetOut(&out)
	root.SetErr(&out)
	root.PersistentFlags().Bool("dry-run", false, "")
	root.PersistentFlags().Bool(jsonFormat, false, "")
	root.PersistentFlags().String("config", "", "")
	root.PersistentFlags().String("cluster", "", "")
	RegisterWith(root, p)
	RegisterImageWith(root, b, nil)
	root.SetArgs(args)
	err := root.Execute()

	return out.String(), err
}

func TestAllDryRunPreviewsRejectJSONWithoutObservations(t *testing.T) {
	cases := [][]string{
		{commandAgent, commandStatus},
		{commandAgent, healthCommand},
		{commandAgent, healthCommand, rpcFlag},
		{commandAgent, logsCommand},
		{commandAgent, installCommand},
		{commandAgent, commandStart},
		{networkCommand, commandStatus},
		{networkCommand, setupCommand},
		{networkCommand, commandTeardown},
		{commandImage, commandBuild},
	}
	for _, command := range cases {
		t.Run(strings.Join(command, "_"), func(t *testing.T) {
			probes := &fakeProbes{}
			builder := &fakeImageBuilder{}

			args := append([]string{jsonFlagName, dryRunFlag}, command...)

			out, err := executeWithImage(t, probes, builder, args...)
			if err == nil || err.Error() != jsonPreviewUnavailable || out != "" || probes.calls != 0 || builder.calls != 0 {
				t.Fatalf("args=%v err=%v out=%q probes=%d builder=%d", args, err, out, probes.calls, builder.calls)
			}
		})
	}
}

func TestRPCPreviewRejectsEmptyAndUnknownCluster(t *testing.T) {
	configPath, err := filepath.Abs("../../k8labs.yaml")
	if err != nil {
		t.Fatal(err)
	}

	probes := &fakeProbes{}
	for _, selection := range []string{"", missingClusterName} {
		out, runErr := execute(
			t,
			probes,
			dryRunFlag,
			"--config",
			configPath,
			clusterFlagName,
			selection,
			commandAgent,
			healthCommand,
			rpcFlag,
		)

		want := `validation error: unknown cluster "` + selection + `"; defined clusters: k8labs`
		if runErr == nil || runErr.Error() != want || out != "" || probes.calls != 0 {
			t.Fatalf("cluster %q: err=%v out=%q calls=%d", selection, runErr, out, probes.calls)
		}
	}
}

func TestPreviewRejectsExplicitEmptyOrUnknownCluster(t *testing.T) {
	configPath, err := filepath.Abs("../../k8labs.yaml")
	if err != nil {
		t.Fatal(err)
	}

	cases := [][]string{
		{commandAgent, commandStatus},
		{commandAgent, healthCommand},
		{commandAgent, logsCommand},
		{networkCommand, commandStatus},
		{commandImage, commandBuild},
	}
	for _, selection := range []string{"", missingClusterName} {
		for _, command := range cases {
			t.Run(strings.Join(command, "_")+"_"+selection, func(t *testing.T) {
				probes := &fakeProbes{}
				builder := &fakeImageBuilder{}

				args := append(
					[]string{dryRunFlag, "--config", configPath, clusterFlagName, selection},
					command...,
				)

				out, runErr := executeWithImage(t, probes, builder, args...)

				want := `validation error: unknown cluster "` + selection + `"; defined clusters: k8labs`
				if runErr == nil || runErr.Error() != want || out != "" ||
					probes.calls != 0 || builder.calls != 0 {
					t.Fatalf("args=%v err=%v out=%q probes=%d builder=%d", args, runErr, out, probes.calls, builder.calls)
				}
			})
		}
	}

	missingConfig := filepath.Join(t.TempDir(), "missing.yaml")

	out, runErr := executeWithImage(
		t,
		&fakeProbes{},
		&fakeImageBuilder{},
		dryRunFlag,
		"--config",
		missingConfig,
		clusterFlagName,
		"",
		commandAgent,
		commandStatus,
	)
	if runErr == nil || !strings.Contains(runErr.Error(), "configuration error") || out != "" {
		t.Fatalf("missing config out=%q err=%v", out, runErr)
	}
}

func TestHostCLIOutputAndFlagValidation(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{
			"agent status invalid output dry run",
			[]string{dryRunFlag, commandAgent, commandStatus, outputFlagName, "text"},
			invalidOutputFormatError,
		},
		{
			"agent status explicit empty output",
			[]string{dryRunFlag, commandAgent, commandStatus, outputFlagName, ""},
			invalidOutputFormatError,
		},
		{
			"network status invalid output dry run",
			[]string{dryRunFlag, networkCommand, commandStatus, outputFlagName, "bogus"},
			invalidOutputFormatError,
		},
		{
			"network status explicit empty output",
			[]string{dryRunFlag, networkCommand, commandStatus, outputFlagName, ""},
			invalidOutputFormatError,
		},
		{
			"agent logs negative lines dry run",
			[]string{dryRunFlag, commandAgent, logsCommand, "--lines", "-1"},
			"lines must be non-negative",
		},
		{
			"agent logs negative lines live",
			[]string{commandAgent, logsCommand, "-n", "-1"},
			"lines must be non-negative",
		},
		{
			"agent health oversized timeout dry run",
			[]string{dryRunFlag, commandAgent, healthCommand, "--timeout", "18446744073709551615"},
			"timeout too large",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			probes := &fakeProbes{}

			out, err := execute(t, probes, tc.args...)
			if err == nil || !strings.Contains(err.Error(), tc.want) || out != "" || probes.calls != 0 {
				t.Fatalf("args=%v err=%v out=%q calls=%d", tc.args, err, out, probes.calls)
			}
		})
	}

	for _, command := range [][]string{
		{dryRunFlag, commandAgent, commandStatus, outputFlagName, commandTable},
		{dryRunFlag, networkCommand, commandStatus, outputFlagName, commandTable},
	} {
		probes := &fakeProbes{}

		out, err := execute(t, probes, command...)
		if err != nil || !strings.Contains(out, "dry-run") || probes.calls != 0 {
			t.Fatalf("args=%v err=%v out=%q calls=%d", command, err, out, probes.calls)
		}
	}
}

type logsRecorder struct {
	fakeProbes
	lines int
}

func (p *logsRecorder) Logs(_ context.Context, _ Options, lines int) ([]byte, error) {
	p.calls++
	p.lines = lines

	return []byte("ok\n"), nil
}

func TestAgentLogsDefaultAndExplicitLineCounts(t *testing.T) {
	probes := &logsRecorder{}

	out, err := execute(t, probes, commandAgent, logsCommand)
	if err != nil || out != "ok\n" || probes.lines != 200 {
		t.Fatalf("default logs: err=%v out=%q lines=%d", err, out, probes.lines)
	}

	probes = &logsRecorder{}

	out, err = execute(t, probes, commandAgent, logsCommand, "--lines", "7")
	if err != nil || out != "ok\n" || probes.lines != 7 {
		t.Fatalf("explicit logs: err=%v out=%q lines=%d", err, out, probes.lines)
	}
}

func TestDryRunPreviewsDoNotWriteStateOrCallAdapters(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("XDG_STATE_HOME", home)

	cases := [][]string{
		{commandAgent, commandStatus},
		{commandAgent, healthCommand},
		{commandAgent, healthCommand, rpcFlag},
		{commandAgent, logsCommand},
		{commandAgent, installCommand},
		{commandAgent, commandStart},
		{networkCommand, commandStatus},
		{networkCommand, setupCommand},
		{networkCommand, commandTeardown},
		{commandImage, commandBuild},
	}
	for _, command := range cases {
		t.Run(strings.Join(command, "_"), func(t *testing.T) {
			probes := &fakeProbes{}
			builder := &fakeImageBuilder{}

			args := append([]string{dryRunFlag}, command...)

			out, err := executeWithImage(t, probes, builder, args...)
			if err != nil || out == "" || probes.calls != 0 || builder.calls != 0 {
				t.Fatalf("args=%v err=%v out=%q probes=%d builder=%d", args, err, out, probes.calls, builder.calls)
			}
		})
	}

	entries, err := os.ReadDir(home)
	if err != nil || len(entries) != 0 {
		t.Fatalf("wrote into home: entries=%v err=%v", entries, err)
	}
}

func TestJSONEscapingAndTextParity(t *testing.T) {
	special := "path<one>&two-café"
	unit := "/unit/" + special
	probes := &fakeProbes{
		agent: AgentReport{
			Address:  special,
			Unit:     &unit,
			Problems: []string{"missing " + special},
		},
		network: NetworkReport{
			Bridge:              special,
			Present:             true,
			Gateway:             special,
			Attached:            []string{special},
			K8netdUnit:          special,
			K8netdSocket:        special,
			K8netdSocketPresent: false,
		},
	}

	assertLiteral := func(label, output string) {
		t.Helper()

		for _, escaped := range []string{`\u003c`, `\u003e`, `\u0026`} {
			if strings.Contains(output, escaped) {
				t.Fatalf("%s escaped HTML characters as %q: %q", label, escaped, output)
			}
		}

		if !strings.Contains(output, special) {
			t.Fatalf("%s missing literal %q: %q", label, special, output)
		}
	}

	for _, command := range [][]string{
		{commandAgent, commandStatus},
		{networkCommand, commandStatus},
	} {
		t.Run(strings.Join(command, "_"), func(t *testing.T) {
			text, err := execute(t, probes, command...)
			if err != nil {
				t.Fatal(err)
			}

			assertLiteral("text", text)

			encoded, err := execute(t, probes, append(command, outputFlagName, jsonFormat)...)
			if err != nil {
				t.Fatal(err)
			}

			if !json.Valid([]byte(encoded)) {
				t.Fatalf("JSON is not valid: %q", encoded)
			}

			assertLiteral("JSON", encoded)
		})
	}

	var out bytes.Buffer
	if err := writeJSON(&out, map[string]string{"path": special}); err != nil {
		t.Fatal(err)
	}

	if !json.Valid(out.Bytes()) {
		t.Fatalf("writeJSON is not valid: %q", out.String())
	}

	assertLiteral("writeJSON", out.String())
}
