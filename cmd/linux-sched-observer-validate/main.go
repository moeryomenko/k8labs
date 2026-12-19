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

	namespaces, sets, err := parseObserverManifests(raw)
	if err != nil {
		return err
	}

	for i := range sets {
		if err := validateDaemonSet(&sets[i], namespaces, allowed, allowNetwork); err != nil {
			return err
		}
	}

	return nil
}

func parseObserverManifests(raw []byte) (map[string]bool, []appsv1.DaemonSet, error) {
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
			return nil, nil, err
		}

		if len(data) == 0 {
			continue
		}

		if err := parseManifestDocument(data, namespaces, &sets); err != nil {
			return nil, nil, err
		}
	}

	if len(namespaces) == 0 || len(sets) == 0 {
		return nil, nil, fmt.Errorf("namespace and DaemonSet required")
	}

	return namespaces, sets, nil
}

func parseManifestDocument(data map[string]any, namespaces map[string]bool, sets *[]appsv1.DaemonSet) error {
	encoded, err := json.Marshal(data)
	if err != nil {
		return err
	}

	switch data["kind"] {
	case "Namespace":
		return addManifestNamespace(encoded, namespaces)
	case "DaemonSet":
		ds, err := parseObservManifestDaemonSet(encoded)
		if err != nil {
			return err
		}

		*sets = append(*sets, ds)

		return nil
	default:
		return fmt.Errorf("unsupported manifest kind %v", data["kind"])
	}
}

func addManifestNamespace(encoded []byte, namespaces map[string]bool) error {
	var ns corev1.Namespace
	if err := json.Unmarshal(encoded, &ns); err != nil {
		return err
	}

	if ns.Name == "" || namespaces[ns.Name] {
		return fmt.Errorf("invalid or duplicate namespace")
	}

	namespaces[ns.Name] = true

	return nil
}

func parseObservManifestDaemonSet(encoded []byte) (appsv1.DaemonSet, error) {
	var ds appsv1.DaemonSet
	if err := json.Unmarshal(encoded, &ds); err != nil {
		return ds, err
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
		return ds, err
	}

	if extra.Spec.Template.Spec.SecurityContext.Privileged != nil &&
		*extra.Spec.Template.Spec.SecurityContext.Privileged {
		return ds, fmt.Errorf("pod is privileged")
	}

	return ds, nil
}

func validateDaemonSet(
	ds *appsv1.DaemonSet,
	namespaces, allowed map[string]bool,
	allowNetwork bool,
) error {
	p := ds.Spec.Template.Spec
	if !validPodIsolation(ds, p, namespaces, allowNetwork) {
		return fmt.Errorf("%s: invalid namespace or pod isolation", ds.Name)
	}

	vols, err := collectObserverVolumes(p.Volumes, allowed)
	if err != nil {
		return err
	}

	if len(p.Containers) == 0 {
		return fmt.Errorf("no observer containers")
	}

	if err := validateObserverContainerList(p.Containers, vols, true); err != nil {
		return err
	}

	if err := validateObserverContainerList(p.InitContainers, vols, false); err != nil {
		return err
	}

	return validateEphemeralObservers(p.EphemeralContainers, vols)
}

func validPodIsolation(
	ds *appsv1.DaemonSet,
	p corev1.PodSpec,
	namespaces map[string]bool,
	allowNetwork bool,
) bool {
	if !namespaces[ds.Namespace] {
		return false
	}

	if !p.HostPID || p.HostIPC {
		return false
	}

	if p.HostNetwork && !allowNetwork {
		return false
	}

	if p.AutomountServiceAccountToken == nil || *p.AutomountServiceAccountToken {
		return false
	}

	return p.NodeSelector["linux-sched/research"] == "observer"
}

func collectObserverVolumes(volumes []corev1.Volume, allowed map[string]bool) (map[string]string, error) {
	vols := map[string]string{}

	for i := range volumes {
		v := &volumes[i]
		if _, exists := vols[v.Name]; exists {
			return nil, fmt.Errorf("duplicate volume %s", v.Name)
		}

		if v.HostPath != nil {
			path := v.HostPath.Path
			if !allowed[path] {
				return nil, fmt.Errorf("unexpected hostPath %q", path)
			}

			vols[v.Name] = path
		} else {
			vols[v.Name] = ""
		}
	}

	return vols, nil
}

func validateObserverContainerList(containers []corev1.Container, vols map[string]string, main bool) error {
	for i := range containers {
		if err := validateObserverContainer(vols, &containers[i], main); err != nil {
			return err
		}
	}

	return nil
}

func validateEphemeralObservers(containers []corev1.EphemeralContainer, vols map[string]string) error {
	for i := range containers {
		c := &containers[i]
		if err := validateObserverContainer(vols, &corev1.Container{Name: c.Name, SecurityContext: c.SecurityContext, VolumeMounts: c.VolumeMounts}, false); err != nil {
			return err
		}
	}

	return nil
}

func validateObserverContainer(vols map[string]string, c *corev1.Container, main bool) error {
	if containerPrivileged(c) {
		return fmt.Errorf("container is privileged")
	}

	if main && !hasObserverCapabilities(containerCapabilities(c)) {
		return fmt.Errorf("observer missing capabilities")
	}

	return validateContainerMounts(vols, c)
}

func containerPrivileged(c *corev1.Container) bool {
	if c.SecurityContext == nil || c.SecurityContext.Privileged == nil {
		return false
	}

	return *c.SecurityContext.Privileged
}

func containerCapabilities(c *corev1.Container) map[corev1.Capability]bool {
	caps := map[corev1.Capability]bool{}
	if c.SecurityContext == nil || c.SecurityContext.Capabilities == nil {
		return caps
	}

	for _, capability := range c.SecurityContext.Capabilities.Add {
		caps[capability] = true
	}

	return caps
}

func hasObserverCapabilities(caps map[corev1.Capability]bool) bool {
	return caps["BPF"] && caps["PERFMON"] && caps["SYS_ADMIN"]
}

func validateContainerMounts(vols map[string]string, c *corev1.Container) error {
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
