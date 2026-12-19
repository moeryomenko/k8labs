// linux-sched-observer-check verifies checked-in node image prerequisites.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var install = regexp.MustCompile(`\bdnf\b.*\binstall\b`)

func installBlocks(text string) string {
	var result, current []string

	collecting := false

	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case install.MatchString(line):
			collecting = true
			current = make([]string, 0, 2)
			current = append(current, line)
		case collecting:
			current = append(current, line)
		default:
			continue
		}

		if !strings.HasSuffix(line, `\`) {
			result = append(result, strings.Join(current, " "))
			collecting = false
		}
	}

	return strings.Join(result, "\n")
}

func hasPackage(block, name string) bool {
	for _, token := range regexp.MustCompile(`[A-Za-z0-9_$\{\}.+-]+`).FindAllString(block, -1) {
		if token == name || strings.HasPrefix(token, name+"-") {
			return true
		}
	}

	return false
}

func check(root string) []string {
	series := filepath.Join(root, "research", "linux-sched")
	provisioner := filepath.Join(root, "packer", "scripts", "01-configure-system.sh")

	b, err := os.ReadFile(provisioner)
	if err != nil {
		return []string{fmt.Sprintf("missing node-image provisioner: %v", err)}
	}

	text := string(b)

	issues := checkObserverProvisioning(series, text)
	for _, m := range []string{"FIXTURE_DIR", "input.mp4", "wrk2", "wrk.lua"} {
		if !strings.Contains(text, m) {
			issues = append(issues, "node-image bake is missing fixture: "+m)
		}
	}

	manifest, err := os.ReadFile(filepath.Join(series, "observers", "observer-daemonset.yaml"))
	if err != nil {
		issues = append(issues, "missing observer DaemonSet")
	} else {
		for _, p := range []string{"/var/lib/linux-sched/fixtures", "/var/lib/linux-sched/bin"} {
			if !strings.Contains(string(manifest), p) {
				issues = append(issues, "observer DaemonSet does not mount fixture path: "+p)
			}
		}
	}

	return issues
}

func checkObserverProvisioning(series, text string) []string {
	block := installBlocks(text)

	var issues []string

	for _, p := range []string{"bpftrace", "perf", "bcc-tools", "libbpf-tools", "python3-bcc", "bpftool"} {
		if !hasPackage(block, p) {
			issues = append(issues, "node image does not install required observer package: "+p)
		}
	}

	if _, err := os.Stat(filepath.Join(series, "telemetry")); err == nil {
		issues = append(issues, "research/linux-sched/telemetry still exists")
	} else if !os.IsNotExist(err) {
		issues = append(issues, err.Error())
	}

	if b, err := os.ReadFile(filepath.Join(series, "capture", "capture-block.sh")); err == nil {
		s := string(b)
		if strings.Contains(s, "privileged: true") || strings.Contains(s, "securityContext") {
			issues = append(issues, "capture creates privileged Pods")
		}

		for _, tool := range []string{"bpftrace", "perf sched", "runqlat"} {
			if !strings.Contains(s, tool) {
				issues = append(issues, "capture missing native tool: "+tool)
			}
		}
	} else {
		issues = append(issues, "missing capture script")
	}

	return issues
}

func main() {
	root := flag.String("root", ".", "repository root")

	flag.Parse()

	if flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		os.Exit(2)
	}

	issues := check(*root)
	if len(issues) > 0 {
		for _, issue := range issues {
			fmt.Fprintln(os.Stderr, "FAIL:", issue)
		}

		os.Exit(1)
	}

	fmt.Println("node-native observer tooling OK")
}
