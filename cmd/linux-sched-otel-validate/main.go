// linux-sched-otel-validate checks offline profiling campaign artifacts.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

func check(root string) error {
	base := filepath.Join(root, "research", "linux-sched")
	otel := filepath.Join(base, "otel")
	paths := []string{
		"k8s/alloy-daemonset.yaml",
		"k8s/alloy-config.alloy.tmpl",
		"host/compose.yaml",
		"profiles.sh",
		"check.sh",
		"k8s/alloy-configmap.yaml",
		"host/provision-volume.sh",
	}

	data, err := loadOtelFiles(otel, paths)
	if err != nil {
		return err
	}

	task, err := readOtelText(filepath.Join(base, "Taskfile.yml"))
	if err != nil {
		return err
	}

	ds := data[paths[0]]
	if err := validateDaemonset(ds); err != nil {
		return err
	}

	active := stripCommentLines(ds)
	if err := checkProfilerManifest(active); err != nil {
		return err
	}

	if err := requireMarker(data[paths[5]], "kind: ConfigMap"); err != nil {
		return err
	}

	if err := checkOtelConfiguration(paths, data, requireMarker); err != nil {
		return err
	}

	if err := checkRequiredMarkers(data[paths[4]], []string{"-/healthy", "All Alloy components are healthy.", "pyroscope_ebpf_pprofs_total", "pyroscope_ebpf_profiling_sessions_failing_total", "df -B1", "-retention-period=", "STOP_BYTES", "profilecli"}); err != nil {
		return err
	}

	return checkRequiredMarkers(task, []string{"linux-sched-otel-check:", "check.sh"})
}

func readOtelText(path string) (string, error) {
	b, err := evidencefile.Read(path, 4<<20)
	return string(b), err
}

func loadOtelFiles(otel string, paths []string) (map[string]string, error) {
	data := map[string]string{}

	for _, p := range paths {
		s, err := readOtelText(filepath.Join(otel, p))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}

		data[p] = s
	}

	return data, nil
}

func stripCommentLines(text string) string {
	var lines []string

	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "#") {
			lines = append(lines, line)
		}
	}

	return strings.Join(lines, "\n")
}

func requireMarker(text, needle string) error {
	if !strings.Contains(text, needle) {
		return fmt.Errorf("missing required artifact marker %q", needle)
	}

	return nil
}

func checkRequiredMarkers(text string, needles []string) error {
	for _, needle := range needles {
		if err := requireMarker(text, needle); err != nil {
			return err
		}
	}

	return nil
}

func checkProfilerManifest(active string) error {
	if strings.Contains(active, "privileged: true") || strings.Contains(active, "privileged:true") {
		return fmt.Errorf("privileged profiler")
	}

	for _, v := range []string{"- BPF", "- PERFMON", "- SYS_PTRACE", "- CHECKPOINT_RESTORE", "- SYS_RESOURCE", "- DAC_READ_SEARCH", "- SYSLOG", "hostPID: true", "mountPath: /sys/kernel/tracing", "kubernetes.io/hostname: __TARGET_NODE__", "grafana/alloy:v1.20.1@sha256:5133c159d34c7acf37a1b6d91682abcb6b28b2a29bae152ff5cf4753296f956c"} {
		if err := requireMarker(active, v); err != nil {
			return err
		}
	}

	if strings.Contains(active, "kind: ConfigMap") {
		return fmt.Errorf("daemonset must not contain a ConfigMap")
	}

	return nil
}

func checkOtelConfiguration(
	paths []string,
	data map[string]string,
	require func(text string, needle string) error,
) error {
	if err := require(data[paths[6]], "PROFILE_SIZE_BYTES"); err != nil {
		return err
	}

	compose := data[paths[2]]
	for _, v := range []string{"grafana/pyroscope:2.4.0@sha256:999dba0da6a9300af264ddba12ac3b78e637ea5bb419852866ba7f2dabe74eaa", "-retention-period=336h", "${PROFILE_VOLUME"} {
		if err := require(compose, v); err != nil {
			return err
		}
	}

	template := data[paths[1]]
	for _, label := range []string{"workload", "scheduler", "node", "kernel", "image", "run_id"} {
		if err := require(template, `target_label  = "`+label+`"`); err != nil {
			return err
		}

		if err := require(data[paths[3]], "--"+strings.ReplaceAll(label, "_", "-")); err != nil {
			return err
		}
	}

	for _, v := range []string{`replacement   = "linux-sched-profile"`, "__PYROSCOPE_URL__"} {
		if err := require(template, v); err != nil {
			return err
		}
	}

	if strings.Contains(template, "otelcol.receiver.otlp") {
		return fmt.Errorf("unsupported OTLP receiver")
	}

	return nil
}

func main() {
	root := flag.String("root", ".", "repository root")

	flag.Parse()

	if flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		os.Exit(2)
	}

	if err := check(*root); err != nil {
		fmt.Fprintln(os.Stderr, "FAIL:", err)
		os.Exit(1)
	}

	fmt.Println("OTel campaign artefacts OK")
}
