// linux-sched-observer-validate checks the offline observer DaemonSet manifest.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"go.yaml.in/yaml/v3"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"

	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

func validate(raw []byte, allowNetwork bool) error {
	allowed := map[string]bool{
		"/sys/kernel/tracing":           true,
		"/sys/kernel/btf":               true,
		"/boot":                         true,
		"/lib/modules":                  true,
		"/usr/src/kernels":              true,
		"/var/tmp/linux-sched":          true,
		"/var/lib/linux-sched/fixtures": true,
		"/var/lib/linux-sched/bin":      true,
		"/sys/fs/cgroup":                true,
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	namespaces := map[string]bool{}
	var sets []appsv1.DaemonSet
	for {
		var data map[string]any
		err := dec.Decode(&data)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if len(data) == 0 {
			continue
		}
		encoded, err := json.Marshal(data)
		if err != nil {
			return err
		}
		switch data["kind"] {
		case "Namespace":
			var ns corev1.Namespace
			if err := json.Unmarshal(encoded, &ns); err != nil {
				return err
			}
			if ns.Name == "" || namespaces[ns.Name] {
				return fmt.Errorf("invalid or duplicate namespace")
			}
			namespaces[ns.Name] = true
		case "DaemonSet":
			var ds appsv1.DaemonSet
			if err := json.Unmarshal(encoded, &ds); err != nil {
				return err
			}
			var extra struct {
				Spec struct {
					Template struct {
						Spec struct {
							SecurityContext struct {
								Privileged *bool `json:"privileged"`
							} `json:"securityContext"`
						} `json:"spec"`
					} `json:"template"`
				} `json:"spec"`
			}
			if err := json.Unmarshal(encoded, &extra); err != nil {
				return err
			}
			if extra.Spec.Template.Spec.SecurityContext.Privileged != nil &&
				*extra.Spec.Template.Spec.SecurityContext.Privileged {
				return fmt.Errorf("pod is privileged")
			}
			sets = append(sets, ds)
		default:
			return fmt.Errorf("unsupported manifest kind %v", data["kind"])
		}
	}
	if len(namespaces) == 0 || len(sets) == 0 {
		return fmt.Errorf("namespace and DaemonSet required")
	}
	for i := range sets {
		ds := &sets[i]
		p := ds.Spec.Template.Spec
		if !namespaces[ds.Namespace] || !p.HostPID || p.HostIPC || (p.HostNetwork && !allowNetwork) ||
			p.AutomountServiceAccountToken == nil ||
			*p.AutomountServiceAccountToken ||
			p.NodeSelector["linux-sched/research"] != "observer" {
			return fmt.Errorf("%s: invalid namespace or pod isolation", ds.Name)
		}
		vols := map[string]string{}
		for i := range p.Volumes {
			v := &p.Volumes[i]
			if _, exists := vols[v.Name]; exists {
				return fmt.Errorf("duplicate volume %s", v.Name)
			}
			if v.HostPath != nil {
				path := v.HostPath.Path
				if !allowed[path] {
					return fmt.Errorf("unexpected hostPath %q", path)
				}
				vols[v.Name] = path
			} else {
				vols[v.Name] = ""
			}
		}
		if len(p.Containers) == 0 {
			return fmt.Errorf("no observer containers")
		}
		for i := range p.Containers {
			c := &p.Containers[i]
			if err := validateObserverContainer(vols, c, true); err != nil {
				return err
			}
		}
		for i := range p.InitContainers {
			c := &p.InitContainers[i]
			if err := validateObserverContainer(vols, c, false); err != nil {
				return err
			}
		}
		for i := range p.EphemeralContainers {
			c := &p.EphemeralContainers[i]
			if err := validateObserverContainer(vols, &corev1.Container{Name: c.Name, SecurityContext: c.SecurityContext, VolumeMounts: c.VolumeMounts}, false); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateObserverContainer(vols map[string]string, c *corev1.Container, main bool) error {
	if c.SecurityContext != nil && c.SecurityContext.Privileged != nil && *c.SecurityContext.Privileged {
		return fmt.Errorf("container is privileged")
	}
	caps := map[corev1.Capability]bool{}
	if c.SecurityContext != nil && c.SecurityContext.Capabilities != nil {
		for _, cap := range c.SecurityContext.Capabilities.Add {
			caps[cap] = true
		}
	}
	if main && (!caps["BPF"] || !caps["PERFMON"] || !caps["SYS_ADMIN"]) {
		return fmt.Errorf("observer missing capabilities")
	}
	for _, m := range c.VolumeMounts {
		if m.MountPath == "/" {
			return fmt.Errorf("mounts host root")
		}
		path, ok := vols[m.Name]
		if !ok {
			return fmt.Errorf("unknown volume %s", m.Name)
		}
		if path != "" && path != "/var/tmp/linux-sched" && !m.ReadOnly {
			return fmt.Errorf("host mount %s must be readOnly", path)
		}
	}
	return nil
}

func main() {
	path := flag.String("manifest", "research/linux-sched/observers/observer-daemonset.yaml", "manifest path")
	flag.Parse()
	if flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		os.Exit(2)
	}
	data, err := evidencefile.Read(*path, 4<<20)
	if err == nil {
		err = validate(data, os.Getenv("LINUX_SCHED_ALLOW_HOST_NETWORK") == "1")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "FAIL:", strings.TrimSpace(err.Error()))
		os.Exit(1)
	}
	fmt.Println("observer manifests OK")
}
