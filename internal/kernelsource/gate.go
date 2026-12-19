// Package kernelsource checks an offline kernel source tree against a pin.
package kernelsource

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

const (
	Commit = "2efb7a11f1aa4d2dc285fe2680cca22cb9f72f64"
	Tag    = "next-20261016"
)

type Interface struct {
	ID      string `yaml:"id"      json:"id"`
	Name    string `yaml:"name"`
	File    string `yaml:"file"    json:"file"`
	Path    string `yaml:"path"`
	Pattern string `yaml:"pattern"`
	Symbol  string `yaml:"symbol"`
}
type Pin struct {
	Commit     string      `yaml:"pinned_commit"`
	Tag        string      `yaml:"pinned_tag"`
	Interfaces []Interface `yaml:"required_interfaces"`
}
type Detail struct {
	ID      string `json:"id"`
	File    string `json:"file"`
	Present bool   `json:"present"`
}
type Inspection struct {
	State      string   `json:"state"`
	SourceRoot string   `json:"source_root"`
	Present    []string `json:"present"`
	Missing    []string `json:"missing"`
	Interfaces []Detail `json:"interfaces"`
}

func Default() Pin {
	return Pin{
		Commit: Commit,
		Tag:    Tag,
		Interfaces: []Interface{
			{ID: "bpf_f_arena_scalar", File: "include/uapi/linux/bpf.h", Pattern: `#define\s+BPF_F_ARENA_SCALAR\b`},
			{
				ID:      "bpf_jit_supports_arena_scalar_x86",
				File:    "arch/x86/net/bpf_jit_comp.c",
				Pattern: "bpf_jit_supports_arena_scalar",
			},
			{ID: "sched_ext_ops_sub_cid_sched_updated", File: "kernel/sched/ext/internal.h", Pattern: "sub_cid_sched_updated"},
		},
	}
}

func Load(path string) (Pin, error) {
	if path == "" {
		dir, err := os.Getwd()
		if err != nil {
			return Pin{}, err
		}

		for {
			candidate := filepath.Join(dir, "kernel_source_pinned.yaml")
			if _, err = os.Stat(candidate); err == nil {
				path = candidate
				break
			} else if !os.IsNotExist(err) {
				return Pin{}, err
			}

			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}

			dir = parent
		}

		if path == "" {
			return Default(), nil
		}
	}

	return readPinFile(path)
}

func readPinFile(path string) (Pin, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Pin{}, err
	}

	var fields map[string]any
	if err := yaml.Unmarshal(raw, &fields); err != nil {
		return Pin{}, err
	}

	if len(fields) == 0 {
		return Pin{}, errors.New("empty pinned source data")
	}

	var p Pin
	if err := yaml.Unmarshal(raw, &p); err != nil {
		return Pin{}, err
	}

	return p, nil
}

func interfaceParts(item Interface) (identifier, filename string, compiled *regexp.Regexp, resultErr error) {
	id := item.ID
	if id == "" {
		id = item.Name
	}

	return parseInterfaceFile(item, id)
}

func parseInterfaceFile(
	item Interface,
	id string,
) (identifier, filename string, compiled *regexp.Regexp, resultErr error) {
	name := item.File
	if name == "" {
		name = item.Path
	}

	pattern := item.Pattern
	if pattern == "" {
		pattern = regexp.QuoteMeta(item.Symbol)
	}

	if id == "" || name == "" || pattern == "" || filepath.IsAbs(name) || filepath.Clean(name) != name || name == ".." ||
		strings.HasPrefix(name, "../") {
		return "", "", nil, errors.New("invalid required interface")
	}

	match, err := regexp.Compile(pattern)

	return id, name, match, err
}

func Inspect(root string, p Pin) (Inspection, error) {
	r := Inspection{State: "missing", SourceRoot: root, Present: []string{}, Missing: []string{}, Interfaces: []Detail{}}
	if root == "" {
		return r, nil
	}

	for _, item := range p.Interfaces {
		id, name, match, err := interfaceParts(item)
		if err != nil {
			return r, err
		}

		raw, err := os.ReadFile(filepath.Join(root, name))

		present := err == nil && match.Match(raw)
		if present {
			r.Present = append(r.Present, id)
		} else {
			r.Missing = append(r.Missing, id)
		}

		r.Interfaces = append(r.Interfaces, Detail{ID: id, File: name, Present: present})
	}

	if len(r.Present) > 0 {
		r.State = "partial"
	}

	if len(r.Present) == len(p.Interfaces) && len(p.Interfaces) > 0 {
		r.State = "complete"
	}

	return r, nil
}

func Check(ctx context.Context, root string, p Pin) []string {
	var issues []string
	if !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(p.Commit) {
		issues = append(issues, "invalid pinned kernel source commit")
	}

	if p.Tag == "" {
		issues = append(issues, "pinned linux-next tag is missing")
	}

	if len(p.Interfaces) == 0 {
		issues = append(issues, "no required interfaces declared")
	}

	for _, item := range p.Interfaces {
		if _, _, _, err := interfaceParts(item); err != nil {
			issues = append(issues, err.Error())
		}
	}

	return checkSourceTree(ctx, root, p, issues)
}

func checkSourceTree(ctx context.Context, root string, p Pin, issues []string) []string {
	if root == "" {
		return issues
	}

	st, err := os.Stat(root)
	if err != nil || !st.IsDir() {
		return append(issues, fmt.Sprintf("kernel source root not found: %s", root))
	}

	result, err := Inspect(root, p)
	if err != nil {
		return append(issues, err.Error())
	}

	for _, name := range result.Missing {
		issues = append(issues, "missing required interface: "+name)
	}

	if _, err = os.Stat(filepath.Join(root, ".git")); err == nil {
		head, e := gitHead(ctx, root)
		if e != nil {
			issues = append(issues, "cannot verify kernel source HEAD: "+e.Error())
		} else if head != p.Commit {
			issues = append(issues, fmt.Sprintf("kernel source HEAD %s != pinned commit %s", head, p.Commit))
		}
	} else if !os.IsNotExist(err) {
		issues = append(issues, "cannot inspect kernel source Git metadata")
	}

	return issues
}

func gitHead(ctx context.Context, root string) (string, error) {
	bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	out, err := exec.CommandContext(bounded, "git", "-C", root, "rev-parse", "HEAD").Output()
	if err == nil {
		return validateGitHead(string(out), "invalid HEAD")
	}

	if bounded.Err() != nil {
		return "", bounded.Err()
	}

	return readGitHeadFile(root)
}

func validateGitHead(raw, invalidError string) (string, error) {
	head := strings.TrimSpace(raw)
	if !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(head) {
		return "", errors.New(invalidError)
	}

	return head, nil
}

func readGitHeadFile(root string) (string, error) {
	gitDir, err := os.OpenRoot(filepath.Join(root, ".git"))
	if err != nil {
		return "", err
	}
	defer func() { _ = gitDir.Close() }()

	data, err := gitDir.ReadFile("HEAD")
	if err != nil {
		return "", err
	}

	head := strings.TrimSpace(string(data))
	if ref, ok := strings.CutPrefix(head, "ref:"); ok {
		head, err = resolveGitRef(gitDir, ref)
		if err != nil {
			return "", err
		}
	}

	return validateGitHead(head, "unreadable Git HEAD")
}

func resolveGitRef(gitDir *os.Root, rawRef string) (string, error) {
	ref := strings.TrimSpace(rawRef)
	if !strings.HasPrefix(ref, "refs/") || strings.Contains(ref, "..") || filepath.Clean(ref) != ref {
		return "", errors.New("invalid Git ref")
	}

	data, err := gitDir.ReadFile(ref)
	if err == nil {
		return strings.TrimSpace(string(data)), nil
	}

	packed, err := gitDir.ReadFile("packed-refs")
	if err != nil {
		return "", err
	}

	return packedGitRef(string(packed), ref), nil
}

func packedGitRef(packed, ref string) string {
	head := ""

	for _, line := range strings.Split(packed, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[1] == ref {
			head = fields[0]
			break
		}
	}

	return head
}
