package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
)

var digestImage = regexp.MustCompile(`@sha256:[a-f0-9]{64}$`)

func validateDaemonset(text string) error {
	p, pErr := decodeProfilingDaemonset(text)
	if pErr != nil {
		return pErr
	}

	for i := range p.Containers {
		c := &p.Containers[i]
		if err := validateProfilerContainer(c.Name, c.Image, c.SecurityContext, c.VolumeMounts, true); err != nil {
			return err
		}
	}

	for i := range p.InitContainers {
		c := &p.InitContainers[i]
		if err := validateProfilerContainer(c.Name, c.Image, c.SecurityContext, c.VolumeMounts, false); err != nil {
			return err
		}
	}

	for i := range p.EphemeralContainers {
		c := &p.EphemeralContainers[i]
		if err := validateProfilerContainer(c.Name, c.Image, c.SecurityContext, c.VolumeMounts, false); err != nil {
			return err
		}
	}

	return nil
}

func validateProfilerContainer(
	name, image string,
	sec *corev1.SecurityContext,
	mounts []corev1.VolumeMount,
	main bool,
) error {
	if !digestImage.MatchString(image) {
		return fmt.Errorf("un-pinned image %s", name)
	}

	if sec != nil && sec.Privileged != nil && *sec.Privileged {
		return fmt.Errorf("privileged container %s", name)
	}

	if main {
		return validateProfilerMain(sec, mounts)
	}

	return nil
}

func validateProfilerMain(sec *corev1.SecurityContext, mounts []corev1.VolumeMount) error {
	if capability, missing := missingProfilerCapability(sec); missing {
		return fmt.Errorf("missing capability %s", capability)
	}

	if !hasTraceMount(mounts) {
		return fmt.Errorf("missing trace mount")
	}

	return nil
}

func missingProfilerCapability(sec *corev1.SecurityContext) (string, bool) {
	caps := map[corev1.Capability]bool{}

	if sec != nil && sec.Capabilities != nil {
		for _, c := range sec.Capabilities.Add {
			caps[c] = true
		}
	}

	for _, c := range []corev1.Capability{"BPF", "PERFMON", "SYS_PTRACE", "CHECKPOINT_RESTORE", "SYS_RESOURCE", "DAC_READ_SEARCH", "SYSLOG"} {
		if !caps[c] {
			return string(c), true
		}
	}

	return "", false
}

func hasTraceMount(mounts []corev1.VolumeMount) bool {
	for _, m := range mounts {
		if m.MountPath == "/sys/kernel/tracing" {
			return true
		}
	}

	return false
}

func decodeProfilingDaemonset(text string) (corev1.PodSpec, error) {
	dec := yaml.NewDecoder(strings.NewReader(text))

	var raw map[string]any
	if err := dec.Decode(&raw); err != nil {
		return corev1.PodSpec{}, err
	}

	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return corev1.PodSpec{}, fmt.Errorf("daemonset must contain one document")
	}

	b, err := json.Marshal(raw)
	if err != nil {
		return corev1.PodSpec{}, err
	}

	var ds appsv1.DaemonSet
	if err := json.Unmarshal(b, &ds); err != nil {
		return corev1.PodSpec{}, err
	}

	if ds.Kind != "DaemonSet" || ds.APIVersion != "apps/v1" || !ds.Spec.Template.Spec.HostPID ||
		ds.Spec.Template.Spec.NodeSelector["kubernetes.io/hostname"] != "__TARGET_NODE__" {
		return corev1.PodSpec{}, fmt.Errorf("invalid profiling DaemonSet identity or placement")
	}

	p := ds.Spec.Template.Spec
	if len(p.Containers) == 0 {
		return corev1.PodSpec{}, fmt.Errorf("missing profiler container")
	}

	return p, nil
}
