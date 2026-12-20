package operational

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const (
	outputParityConfigFlag  = "--config"
	outputParityQuietFlag   = "--quiet"
	outputParityDryRunFlag  = "--dry-run"
	outputParityJSONFlag    = "--json"
	outputParityClusterFlag = "--cluster"
)

const (
	outputParityCluster     = "cluster"
	outputParitySnapshot    = "snapshot"
	outputParityCache       = "cache"
	outputParityImage       = "image"
	outputParityAgent       = "agent"
	outputParityNetwork     = "network"
	outputParityValidate    = "validate"
	outputParityList        = "list"
	outputParityStatus      = "status"
	outputParityPrune       = "prune"
	outputParityVerify      = "verify"
	outputParityRestore     = "restore"
	outputParityDelete      = "delete"
	outputParityUp          = "up"
	outputParityDown        = "down"
	outputParityShutdown    = "shutdown"
	outputParityKubeconfig  = "kubeconfig"
	outputParityHealth      = "health"
	outputParityRPCFlag     = "--rpc"
	outputParityOutputFlag  = "--output"
	outputParityBogus       = "bogus"
	outputParityHighTimeout = "3600"
	outputParityZeroTimeout = "0"
	outputParitySnapshotID  = "2026-10-15T12-00-00Z"
	outputParitySpecialText = "path<one>&two-café"
)

const (
	outputParityKeepZeroError = "error: validation error: --keep must be greater than zero; use `snapshot delete <id>` to remove a specific snapshot\n"
	outputParityJSONReject    = "error: JSON preview unavailable\n"
	outputParityTimingTarget  = "k8labs::progress::timing"
	outputParityInfoLevel     = "INFO"
	outputParityWarnLevel     = "WARN"
	outputParitySlowNote      = "slow operation"
	outputParityFinishedNote  = "operation finished"
)

func normalizeOutputTiming(text string) string {
	timestamp := regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{6}Z`)
	jsonDuration := regexp.MustCompile(`"duration_ms":\d+`)
	durationMS := regexp.MustCompile(`duration_ms=\d+`)
	slowTook := regexp.MustCompile(`(slow operation: .+ took )\S+( \(threshold )`)

	lines := strings.Split(text, "\n")
	for index, line := range lines {
		line = timestamp.ReplaceAllString(line, "<time>")
		line = jsonDuration.ReplaceAllString(line, `"duration_ms":<duration>`)
		line = durationMS.ReplaceAllString(line, "duration_ms=<duration>")
		line = slowTook.ReplaceAllString(line, `${1}<duration>${2}`)
		lines[index] = line
	}

	return strings.Join(lines, "\n")
}

func outputParityTimingLine(operation string) string {
	return "<time>  INFO operation finished operation=" + operation + " duration_ms=<duration>\n"
}

func TestLifecyclePreviewTimingParity(t *testing.T) {
	lab := newLegacyLab(t)

	cases := []struct {
		name string
		args []string
	}{
		{"cluster up", []string{outputParityDryRunFlag, outputParityCluster, outputParityUp}},
		{"cluster down", []string{outputParityDryRunFlag, outputParityCluster, outputParityDown}},
		{"cluster shutdown", []string{outputParityDryRunFlag, outputParityCluster, outputParityShutdown}},
		{"cluster kubeconfig", []string{outputParityDryRunFlag, outputParityCluster, outputParityKubeconfig}},
		{
			"snapshot restore",
			[]string{outputParityDryRunFlag, outputParitySnapshot, outputParityRestore, outputParitySnapshotID},
		},
		{
			"snapshot delete",
			[]string{outputParityDryRunFlag, outputParitySnapshot, outputParityDelete, outputParitySnapshotID},
		},
		{"snapshot prune", []string{outputParityDryRunFlag, outputParitySnapshot, outputParityPrune}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{outputParityConfigFlag, lab.config}, tc.args...)
			loud := runLegacyTimingCLI(t, lab, outputParityHighTimeout, args...)
			quiet := runLegacyTimingCLI(
				t,
				lab,
				outputParityHighTimeout,
				append([]string{outputParityQuietFlag}, args...)...,
			)

			if loud.code != 0 || !strings.Contains(loud.stdout, "Plan: "+tc.name) {
				t.Fatalf("loud code=%d stdout=%q stderr=%q", loud.code, loud.stdout, loud.stderr)
			}

			if got := normalizeOutputTiming(loud.stderr); got != outputParityTimingLine(tc.name) {
				t.Fatalf("loud stderr = %q", got)
			}

			if strings.Contains(loud.stdout, outputParityFinishedNote) {
				t.Fatalf("timing leaked into stdout: %q", loud.stdout)
			}

			if quiet.code != 0 || quiet.stdout != loud.stdout || quiet.stderr != "" {
				t.Fatalf("quiet code=%d stdout=%q stderr=%q loud stdout=%q", quiet.code, quiet.stdout, quiet.stderr, loud.stdout)
			}
		})
	}
}

func TestLifecyclePreviewTimingSlowWarningAndJSON(t *testing.T) {
	lab := newLegacyLab(t)
	base := []string{outputParityConfigFlag, lab.config, outputParityDryRunFlag, outputParitySnapshot, outputParityPrune}

	t.Run("slow human warns without quiet", func(t *testing.T) {
		result := runLegacyTimingCLI(t, lab, outputParityZeroTimeout, base...)
		want := outputParityTimingLine("snapshot prune") +
			"<time>  WARN slow operation operation=snapshot prune duration_ms=<duration> threshold_ms=0\n" +
			"slow operation: snapshot prune took <duration> (threshold 0ms)\n"

		if result.code != 0 || !strings.Contains(result.stdout, "Plan: snapshot prune") {
			t.Fatalf("code=%d stdout=%q stderr=%q", result.code, result.stdout, result.stderr)
		}

		if got := normalizeOutputTiming(result.stderr); got != want {
			t.Fatalf("stderr normalized = %q, want %q", got, want)
		}
	})

	t.Run("slow quiet emits only plain warning", func(t *testing.T) {
		args := append([]string{outputParityQuietFlag}, base...)
		result := runLegacyTimingCLI(t, lab, outputParityZeroTimeout, args...)
		want := "slow operation: snapshot prune took <duration> (threshold 0ms)\n"

		if result.code != 0 || !strings.Contains(result.stdout, "Plan: snapshot prune") {
			t.Fatalf("code=%d stdout=%q stderr=%q", result.code, result.stdout, result.stderr)
		}

		if got := normalizeOutputTiming(result.stderr); got != want {
			t.Fatalf("stderr normalized = %q, want %q", got, want)
		}

		for _, forbidden := range []string{outputParityInfoLevel, outputParityWarnLevel, "duration_ms"} {
			if strings.Contains(result.stderr, forbidden) {
				t.Fatalf("quiet slow stderr contains %q: %q", forbidden, result.stderr)
			}
		}
	})

	t.Run("json logs timing record to stderr", func(t *testing.T) {
		args := append([]string{outputParityJSONFlag}, base...)
		result := runLegacyTimingCLI(t, lab, outputParityHighTimeout, args...)
		want := `{"timestamp":"<time>","level":"INFO","fields":{"message":"operation finished","operation":"snapshot prune","duration_ms":<duration>},"target":"` +
			outputParityTimingTarget + `"}` + "\n" + outputParityJSONReject

		if result.code != 1 || result.stdout != "" {
			t.Fatalf("code=%d stdout=%q stderr=%q", result.code, result.stdout, result.stderr)
		}

		if got := normalizeOutputTiming(result.stderr); got != want {
			t.Fatalf("stderr normalized = %q, want %q", got, want)
		}
	})
}

func TestLifecyclePreviewTimingValidationAndParseErrors(t *testing.T) {
	lab := newLegacyLab(t)

	t.Run("validation error is timed", func(t *testing.T) {
		args := []string{
			outputParityConfigFlag, lab.config,
			outputParityDryRunFlag, outputParitySnapshot, outputParityPrune, "--keep", "0",
		}
		result := runLegacyTimingCLI(t, lab, outputParityHighTimeout, args...)
		want := outputParityTimingLine("snapshot prune") + outputParityKeepZeroError

		if result.code != 1 || result.stdout != "" {
			t.Fatalf("code=%d stdout=%q stderr=%q", result.code, result.stdout, result.stderr)
		}

		if got := normalizeOutputTiming(result.stderr); got != want {
			t.Fatalf("stderr normalized = %q, want %q", got, want)
		}

		quiet := runLegacyTimingCLI(
			t,
			lab,
			outputParityHighTimeout,
			append([]string{outputParityQuietFlag}, args...)...,
		)
		if quiet.code != 1 || quiet.stdout != "" || quiet.stderr != outputParityKeepZeroError {
			t.Fatalf("quiet code=%d stdout=%q stderr=%q", quiet.code, quiet.stdout, quiet.stderr)
		}
	})

	t.Run("parse error is not timed", func(t *testing.T) {
		args := []string{
			outputParityConfigFlag, lab.config,
			outputParityDryRunFlag, outputParitySnapshot, outputParityPrune,
			outputParityOutputFlag, outputParityBogus,
		}
		result := runLegacyTimingCLI(t, lab, outputParityHighTimeout, args...)

		if result.code != 2 || result.stdout != "" || result.stderr != parserEdgeOutputBogus {
			t.Fatalf("code=%d stdout=%q stderr=%q", result.code, result.stdout, result.stderr)
		}

		if strings.Contains(result.stderr, outputParityFinishedNote) {
			t.Fatalf("parse error emitted timing: %q", result.stderr)
		}
	})
}

func TestEmptyAndUnknownClusterWordingAcrossCommands(t *testing.T) {
	lab := newLegacyLab(t)
	commands := []struct {
		name string
		args []string
	}{
		{"cluster list", []string{outputParityCluster, outputParityList}},
		{"cluster status dry", []string{outputParityDryRunFlag, outputParityCluster, outputParityStatus}},
		{"snapshot list", []string{outputParitySnapshot, outputParityList}},
		{"snapshot prune preview", []string{outputParityDryRunFlag, outputParitySnapshot, outputParityPrune}},
		{"cache verify", []string{outputParityCache, outputParityVerify}},
		{"image list", []string{outputParityImage, outputParityList}},
		{"validate", []string{outputParityValidate}},
		{"cluster up preview", []string{outputParityDryRunFlag, outputParityCluster, outputParityUp}},
		{"agent status preview", []string{outputParityDryRunFlag, outputParityAgent, outputParityStatus}},
		{"network status preview", []string{outputParityDryRunFlag, outputParityNetwork, outputParityStatus}},
		{
			"agent health rpc preview",
			[]string{outputParityDryRunFlag, outputParityAgent, outputParityHealth, outputParityRPCFlag},
		},
	}

	for _, selection := range []string{"", outputParityBogus} {
		for _, command := range commands {
			t.Run(selection+"_"+command.name, func(t *testing.T) {
				args := []string{
					outputParityQuietFlag,
					outputParityConfigFlag, lab.config,
					outputParityClusterFlag, selection,
				}
				args = append(args, command.args...)

				result := runLegacyCLI(t, lab, lab.dir, args...)
				want := `error: validation error: unknown cluster "` + selection + `"; defined clusters: k8labs` + "\n"

				if result.code != 1 || result.stdout != "" || result.stderr != want {
					t.Fatalf("code=%d stdout=%q stderr=%q, want %q", result.code, result.stdout, result.stderr, want)
				}
			})
		}
	}

	entries, err := os.ReadDir(lab.home)
	if err != nil || len(entries) != 0 {
		t.Fatalf("rejected selections touched home: entries=%v err=%v", entries, err)
	}
}

func TestOperationalJSONOutputEscaping(t *testing.T) {
	lab := newLegacyLab(t)
	special := outputParitySpecialText

	raw, err := os.ReadFile(lab.config)
	if err != nil {
		t.Fatal(err)
	}

	repoManifest := filepath.Join(repositoryRoot(t), "capi", "cluster.yaml")
	specialManifest := filepath.Join(lab.dir, "capi-"+special, "cluster.yaml")

	mutated := strings.Replace(
		string(raw),
		"    manifest: "+repoManifest,
		"    manifest: "+specialManifest,
		1,
	)
	if mutated == string(raw) {
		t.Fatal("configuration missing manifest line")
	}

	config := lab.writeConfig(t, "special.yaml", mutated)

	for _, output := range [][]string{
		{outputParityQuietFlag, outputParityConfigFlag, config, outputParityCluster, outputParityList, outputParityOutputFlag, "json"},
		{outputParityQuietFlag, outputParityConfigFlag, config, outputParityCluster, outputParityList},
	} {
		result := runLegacyCLI(t, lab, lab.dir, output...)
		if result.code != 0 || result.stderr != "" {
			t.Fatalf("args=%v code=%d stdout=%q stderr=%q", output, result.code, result.stdout, result.stderr)
		}

		for _, escaped := range []string{`\u003c`, `\u003e`, `\u0026`} {
			if strings.Contains(result.stdout, escaped) {
				t.Fatalf("args=%v escaped HTML as %q: %q", output, escaped, result.stdout)
			}
		}

		if !strings.Contains(result.stdout, special) {
			t.Fatalf("args=%v missing literal %q: %q", output, special, result.stdout)
		}
	}
}
