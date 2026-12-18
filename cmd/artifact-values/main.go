// Command artifact-values emits verified lock records for shell downloaders.
package main

import (
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/moeryomenko/k8labs/internal/lockfile"
)

type artifact struct {
	ID      string `yaml:"id"`
	Version string `yaml:"version"`
	URL     string `yaml:"url"`
	SHA     string `yaml:"sha256"`
}
type lock struct {
	Schema int `yaml:"schema_version"`
	Kernel struct {
		Stock struct {
			Version string     `yaml:"version"`
			RPMs    []artifact `yaml:"rpms"`
		} `yaml:"stock"`
	} `yaml:"kernel_comparison"`
	Artifacts []artifact `yaml:"artifacts"`
	Upgrade   []artifact `yaml:"guest_upgrade_artifacts"`
}
type manifest struct {
	Settings struct {
		Kernel string `yaml:"kernel_version"`
	} `yaml:"settings"`
	Entries []struct {
		Name    string `yaml:"name"`
		Version string `yaml:"version"`
		Sources []struct {
			ID  string `yaml:"artifact_id"`
			URL string `yaml:"url"`
		} `yaml:"sources"`
	} `yaml:"sysexts"`
}

func load(lockPath string) (lock, error) {
	var v lock
	// #nosec G703 -- The caller supplies the exact lockfile path to read.
	b, err := os.ReadFile(lockPath)
	if err != nil {
		return v, err
	}
	if err := lockfile.Validate(b); err != nil {
		return v, err
	}
	err = yaml.Unmarshal(b, &v)
	if err != nil {
		return v, err
	}
	if v.Schema != 2 {
		return v, fmt.Errorf("unsupported lock schema")
	}
	return v, nil
}
func valid(s string) bool { return s != "" && !strings.ContainsAny(s, "|\t\r\n") }
func run(args []string, out io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("operation required")
	}
	switch args[0] {
	case stockLabel:
		if len(args) != 3 {
			return fmt.Errorf("stock LOCK VERSION")
		}
		l, e := load(args[1])
		if e != nil {
			return e
		}
		if l.Kernel.Stock.Version != args[2] {
			return fmt.Errorf("lock stock kernel %s != requested %s", l.Kernel.Stock.Version, args[2])
		}
		if len(l.Kernel.Stock.RPMs) == 0 {
			return fmt.Errorf("no stock RPMs")
		}
		safeName := regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)
		digest := regexp.MustCompile(`^[0-9a-f]{64}$`)
		ids, names := map[string]bool{}, map[string]bool{}
		for _, a := range l.Kernel.Stock.RPMs {
			u, err := url.Parse(a.URL)
			if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery || u.RawPath != "" {
				return fmt.Errorf("invalid RPM URL")
			}
			name := path.Base(u.Path)
			if !strings.HasSuffix(name, ".rpm") || !safeName.MatchString(name) || !strings.HasSuffix(a.URL, "/"+name) || !safeName.MatchString(a.ID) || !digest.MatchString(a.SHA) || ids[a.ID] || names[name] {
				return fmt.Errorf("invalid or duplicate RPM entry")
			}
			ids[a.ID], names[name] = true, true
		}
		for _, a := range l.Kernel.Stock.RPMs {
			if _, e = fmt.Fprintf(out, "%s\t%s\t%s\n", a.URL, a.SHA, a.ID); e != nil {
				return e
			}
		}
		return nil
	case "sysext":
		if len(args) != 3 {
			return fmt.Errorf("sysext MANIFEST LOCK")
		}
		l, e := load(args[2])
		if e != nil {
			return e
		}
		// #nosec G703 -- MANIFEST is the exact input path chosen by the caller.
		b, e := os.ReadFile(args[1])
		if e != nil {
			return e
		}
		var m manifest
		if e := yaml.Unmarshal(b, &m); e != nil {
			return e
		}
		artifacts := map[string]artifact{}
		for _, a := range append(l.Artifacts, l.Upgrade...) {
			if _, ok := artifacts[a.ID]; ok {
				return fmt.Errorf("duplicate artifact %s", a.ID)
			}
			artifacts[a.ID] = a
		}
		entries := map[string]int{}
		for i, v := range m.Entries {
			if _, ok := entries[v.Name]; ok {
				return fmt.Errorf("duplicate extension %s", v.Name)
			}
			entries[v.Name] = i
		}
		values := []string{m.Settings.Kernel}
		for _, name := range []string{"kubelet", "cri-o", "crun", "cni", "etcd", "kubernetes-cp", "perfetto"} {
			index, ok := entries[name]
			if !ok {
				return fmt.Errorf("extension missing %s", name)
			}
			entry := m.Entries[index]
			if len(entry.Sources) != 1 {
				return fmt.Errorf("%s requires one locked source", name)
			}
			src := entry.Sources[0]
			a, ok := artifacts[src.ID]
			if !ok || a.Version != entry.Version || a.URL != src.URL {
				return fmt.Errorf("%s source differs from lock", name)
			}
			values = append(values, entry.Version, a.SHA, a.URL)
		}
		for _, v := range values {
			if !valid(v) {
				return fmt.Errorf("empty or unsafe value")
			}
		}
		_, e = fmt.Fprintln(out, strings.Join(values, "|"))
		return e
	default:
		return fmt.Errorf("unknown operation")
	}
}
func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
