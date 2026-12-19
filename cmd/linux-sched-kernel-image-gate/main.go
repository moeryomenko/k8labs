// linux-sched-kernel-image-gate checks local pinned image inputs offline.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

const (
	stock  = "7.3.0-65.fc46"
	custom = "7.3.0-k8labs"
	source = "2efb7a11f1aa4d2dc285fe2680cca22cb9f72f64"
)

func read(root, path string) (string, error) {
	b, err := evidencefile.Read(filepath.Join(root, path), 4<<20)
	return string(b), err
}

func variable(text, name string) (string, error) {
	r := regexp.MustCompile(`(?s)variable\s+"` + regexp.QuoteMeta(name) + `"\s*\{([^}]*)\}`)

	m := r.FindAllStringSubmatch(text, -1)
	if len(m) != 1 {
		return "", fmt.Errorf("missing or duplicate %s", name)
	}

	d := regexp.MustCompile(`(?m)^\s*default\s*=\s*"([^"]+)"`).FindAllStringSubmatch(m[0][1], -1)
	if len(d) != 1 {
		return "", fmt.Errorf("invalid default for %s", name)
	}

	return d[0][1], nil
}

func check(root string) error {
	if err := checkPackerVariables(root); err != nil {
		return err
	}

	if err := checkLockKernel(root); err != nil {
		return err
	}

	if err := checkManifestKernel(root); err != nil {
		return err
	}

	if err := checkProvisioner(root); err != nil {
		return err
	}

	return checkKernelDocs(root)
}

func checkPackerVariables(root string) error {
	packer, err := read(root, "packer/variables.pkr.hcl")
	if err != nil {
		return err
	}

	for name, want := range map[string]string{"kernel_version": stock, "custom_kernel_version": custom} {
		got, err := variable(packer, name)
		if err != nil || got != want {
			return fmt.Errorf("packer %s mismatch", name)
		}
	}

	return nil
}

func checkLockKernel(root string) error {
	lock, err := read(root, "versions.lock.yaml")
	if err != nil {
		return err
	}

	var l struct {
		Fedora struct {
			Kernel string `yaml:"kernel"`
		} `yaml:"fedora"`
	}
	if err = yaml.Unmarshal([]byte(lock), &l); err != nil || l.Fedora.Kernel != stock {
		return fmt.Errorf("versions.lock.yaml kernel mismatch")
	}

	return nil
}

func checkManifestKernel(root string) error {
	manifest, err := read(root, "extensions/manifest.yaml")
	if err != nil {
		return err
	}

	var m struct {
		Settings struct {
			Kernel string `yaml:"kernel_version"`
		} `yaml:"settings"`
	}
	if err = yaml.Unmarshal([]byte(manifest), &m); err != nil || m.Settings.Kernel != stock {
		return fmt.Errorf("extensions manifest kernel mismatch")
	}

	return nil
}

func checkProvisioner(root string) error {
	p, err := read(root, "packer/scripts/01-configure-system.sh")
	if err != nil {
		return err
	}

	if strings.Contains(p, "Exact kernel") && strings.Contains(p, "is unavailable") {
		return fmt.Errorf("provisioner is not fail-closed")
	}

	for _, s := range []string{"kernel-modules-extra-", "kernel-k8labs", "CUSTOM_KERNEL_REPO_URL"} {
		if !strings.Contains(p, s) {
			return fmt.Errorf("provisioner missing %s", s)
		}
	}

	return nil
}

func checkKernelDocs(root string) error {
	for _, path := range []string{"research/linux-sched/GATES.md", "research/linux-sched/README.md"} {
		doc, err := read(root, path)
		if err != nil {
			return err
		}

		if !strings.Contains(doc, "BPF_F_ARENA_SCALAR") || !strings.Contains(doc, source) {
			return fmt.Errorf("%s missing source contract", path)
		}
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

	fmt.Println("kernel image contract OK")
}
