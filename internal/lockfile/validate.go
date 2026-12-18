package lockfile

import (
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var mutable = regexp.MustCompile(`(?i)(^|[/:@])(latest|main|master)($|[/:@])`)
var pinned = regexp.MustCompile(`@sha256:[0-9a-f]{64}$`)
var digest = regexp.MustCompile(`^[0-9a-f]{64}$`)
var commit = regexp.MustCompile(`^[0-9a-f]{40}$`)
var version = regexp.MustCompile(`^v1\.([0-9]+)\.([0-9]+)$`)

// Validate checks the operational v2 lock contract before it is consumed.
func Validate(raw []byte) error {
	canonical, err := Canonical(raw)
	if err != nil {
		return err
	}
	var m map[string]any
	if err = json.Unmarshal(canonical, &m); err != nil || m == nil {
		return fmt.Errorf("lock must contain a mapping")
	}
	required := [][]string{{"fedora", "kernel"}, {kubernetesLabel, versionKey}, {kubernetesLabel, "cri_o"}, {kubernetesLabel, "crun"}, {"cilium", versionKey}, {"cluster_api", versionKey}, {"kind", versionKey}, {"kind", "node_image"}, {"packer", versionKey}, {"cloud_hypervisor", versionKey}}
	for _, path := range required {
		v := any(m)
		for _, key := range path {
			node, ok := v.(map[string]any)
			if !ok {
				return fmt.Errorf("missing lock field: %s", strings.Join(path, "."))
			}
			v = node[key]
		}
		s, ok := v.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return fmt.Errorf("missing or invalid lock field: %s", strings.Join(path, "."))
		}
	}
	var walk func(any) error
	walk = func(v any) error {
		switch x := v.(type) {
		case string:
			if mutable.MatchString(x) {
				return fmt.Errorf("mutable reference: %s", x)
			}
		case map[string]any:
			for _, c := range x {
				if err := walk(c); err != nil {
					return err
				}
			}
		case []any:
			for _, c := range x {
				if err := walk(c); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err = walk(m); err != nil {
		return err
	}
	if m["schema_version"] != float64(2) {
		return fmt.Errorf("lock.schema_version 2 is required")
	}
	kind := m["kind"].(map[string]any)
	if !pinned.MatchString(kind["node_image"].(string)) {
		return fmt.Errorf("kind.node_image must be pinned by a sha256 digest")
	}
	provider, ok := m["cluster_api_hypervisor"].(map[string]any)
	if !ok {
		return fmt.Errorf("invalid cluster_api_hypervisor")
	}
	if provider[versionKey] != "v0.3.17" {
		return fmt.Errorf("cluster_api_hypervisor.version must be v0.3.17")
	}
	if v, ok := provider["commit"].(string); !ok || !commit.MatchString(v) {
		return fmt.Errorf("invalid provider commit")
	}
	source, ok := provider["source"].(map[string]any)
	if !ok {
		return fmt.Errorf("invalid provider source")
	}
	sourceURL, ok := source["url"].(string)
	parsedSource, sourceErr := url.Parse(sourceURL)
	if !ok || sourceErr != nil || parsedSource.Scheme != "https" || parsedSource.Host == "" || parsedSource.User != nil {
		return fmt.Errorf("provider source url must use HTTPS")
	}
	sourceDigest, ok := source["sha256"].(string)
	if !ok || !digest.MatchString(sourceDigest) {
		return fmt.Errorf("invalid provider source sha256")
	}
	image, ok := provider["image"].(map[string]any)
	if !ok {
		return fmt.Errorf("invalid provider image")
	}
	ref, ok := image["reference"].(string)
	if !ok || !pinned.MatchString(ref) {
		return fmt.Errorf("provider image requires sha256 digest")
	}
	images, ok := m["oci_images"].([]any)
	if !ok {
		return fmt.Errorf("lock.oci_images must be a list")
	}
	for _, v := range images {
		item, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("invalid oci image")
		}
		ref, ok := item["reference"].(string)
		if !ok || !pinned.MatchString(ref) || item["platform"] != "linux/amd64" {
			return fmt.Errorf("invalid pinned oci image")
		}
	}
	artifacts := map[string]map[string]any{}
	paths := map[string]bool{}
	for _, group := range []string{"artifacts", "guest_upgrade_artifacts"} {
		v, exists := m[group]
		if !exists && group == "guest_upgrade_artifacts" {
			continue
		}
		list, ok := v.([]any)
		if !ok {
			return fmt.Errorf("lock.%s must be a list", group)
		}
		for _, a := range list {
			item, ok := a.(map[string]any)
			if !ok {
				return fmt.Errorf("invalid artifact")
			}
			id, ok := item["id"].(string)
			if !ok || strings.TrimSpace(id) == "" {
				return fmt.Errorf("invalid artifact id")
			}
			if artifacts[id] != nil {
				return fmt.Errorf("duplicate artifact id: %s", id)
			}
			path, ok := item["cache_path"].(string)
			if !ok || path == "" || filepath.IsAbs(path) || hasParent(path) {
				return fmt.Errorf("invalid relative path")
			}
			if paths[path] {
				return fmt.Errorf("duplicate artifact cache path: %s", path)
			}
			d, ok := item["sha256"].(string)
			if !ok || !digest.MatchString(d) {
				return fmt.Errorf("invalid artifact sha256")
			}
			u, ok := item["url"].(string)
			parsed, e := url.Parse(u)
			if !ok || e != nil || parsed.Scheme != "https" || parsed.Host == "" {
				return fmt.Errorf("artifact url must use HTTPS")
			}
			for _, k := range []string{"component", versionKey} {
				if value, found := item[k]; found {
					s, ok := value.(string)
					if !ok || strings.TrimSpace(s) == "" {
						return fmt.Errorf("invalid artifact %s", k)
					}
				}
			}
			paths[path] = true
			artifacts[id] = item
		}
	}
	stages, ok := m["kubernetes_upgrade_matrix"].([]any)
	if !ok || len(stages) == 0 {
		return fmt.Errorf("kubernetes_upgrade_matrix must be non-empty")
	}
	previous := -1
	for _, v := range stages {
		stage, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("invalid upgrade stage")
		}
		k, kok := stage[kubernetesLabel].(string)
		c, cok := stage["cri_o"].(string)
		km, cm := version.FindStringSubmatch(k), version.FindStringSubmatch(c)
		if !kok || !cok || km == nil || cm == nil {
			return fmt.Errorf("invalid upgrade version")
		}
		if km[1] != cm[1] {
			return fmt.Errorf("upgrade versions must use same minor")
		}
		n, parseErr := strconv.Atoi(km[1])
		if parseErr != nil {
			return fmt.Errorf("invalid upgrade minor")
		}
		if previous >= 0 && n != previous+1 {
			return fmt.Errorf("upgrade minors must be sequential")
		}
		previous = n
		for field, component := range map[string]string{"kubelet_artifact": "kubelet", "control_plane_artifact": "kubernetes-control-plane", "cri_o_artifact": "cri-o"} {
			id, _ := stage[field].(string)
			a := artifacts[id]
			expected := k
			if field == "cri_o_artifact" {
				expected = c
			}
			if a == nil || a["component"] != component || a[versionKey] != expected {
				return fmt.Errorf("invalid upgrade artifact %s", field)
			}
		}
	}
	last := stages[len(stages)-1].(map[string]any)
	kube := m[kubernetesLabel].(map[string]any)
	if last[kubernetesLabel] != kube[versionKey] || last["cri_o"] != kube["cri_o"] {
		return fmt.Errorf("last upgrade stage must match target")
	}
	return nil
}

func hasParent(path string) bool {
	for _, part := range strings.Split(filepath.ToSlash(path), "/") {
		if part == ".." {
			return true
		}
	}
	return false
}
