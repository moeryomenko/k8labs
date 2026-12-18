package validation

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/moeryomenko/k8labs/internal/config"
)

func lookup(m map[string]any, keys ...string) any {
	var v any = m
	for _, k := range keys {
		item, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = item[k]
	}
	return v
}
func nonempty(v any) bool { s, ok := v.(string); return ok && strings.TrimSpace(s) != "" }
func integer(v any) (int, bool) {
	switch x := v.(type) {
	case int:
		if x >= 0 {
			return x, true
		}
	case uint64:
		if x <= uint64(^uint(0)>>1) {
			return int(x), true
		}
	}
	return 0, false
}

type sourcedObject struct {
	object map[string]any
	path   string
}

func loadSourcedObjects(paths []string) ([]sourcedObject, error) {
	var objs []sourcedObject
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			return nil, err
		}
		d := yaml.NewDecoder(f)
		for {
			var m map[string]any
			err = d.Decode(&m)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				_ = f.Close()
				return nil, err
			}
			if len(m) > 0 {
				objs = append(objs, sourcedObject{object: m, path: p})
			}
		}
		if err = f.Close(); err != nil {
			return nil, err
		}
	}
	return objs, nil
}

func loadObjects(paths []string) ([]map[string]any, error) {
	sourced, err := loadSourcedObjects(paths)
	if err != nil {
		return nil, err
	}
	objects := make([]map[string]any, 0, len(sourced))
	for _, item := range sourced {
		objects = append(objects, item.object)
	}
	return objects, nil
}

// CheckManifestTopology checks relationships within a manifest set even when
// no configuration is available for cross-checking it.
func CheckManifestTopology(paths []string) error {
	return CheckSelectedManifestTopology(paths, "")
}

// CheckSelectedManifestTopology limits cluster topology checks to the
// configured cluster when expected is nonempty.
func CheckSelectedManifestTopology(paths []string, expected string) error {
	objects, err := loadSourcedObjects(paths)
	if err != nil {
		return err
	}
	classes := map[string]map[string]any{}
	var issues Issues
	for _, item := range objects {
		o := item.object
		kind, _ := o["kind"].(string)
		if kind == "ClusterClass" {
			name, _ := lookup(o, "metadata", "name").(string)
			if _, exists := classes[name]; !exists {
				classes[name] = o
			}
		}
	}
	for _, item := range objects {
		cluster := item.object
		kind, _ := cluster["kind"].(string)
		if kind != "Cluster" {
			continue
		}
		name, _ := lookup(cluster, "metadata", "name").(string)
		if expected != "" && name != expected {
			continue
		}
		className, _ := lookup(cluster, "spec", "topology", "classRef", "name").(string)
		class := classes[className]
		if class == nil {
			return fmt.Errorf("cluster %s references undeclared ClusterClass %s", name, className)
		}
		clusterNS, hasClusterNS := lookup(cluster, "metadata", "namespace").(string)
		classNS, hasClassNS := lookup(class, "metadata", "namespace").(string)
		if hasClusterNS != hasClassNS || clusterNS != classNS {
			return fmt.Errorf("cluster %s and ClusterClass %s namespaces differ", name, className)
		}
		label, _ := lookup(cluster, "metadata", "labels", "cluster.x-k8s.io/cluster-name").(string)
		if label != name {
			issues = append(issues, fmt.Sprintf("%s: Cluster %s: metadata.labels holds cluster.x-k8s.io/cluster-name %q, which does not match the Cluster name %q; ClusterResourceSet selectors would target a different cluster", item.path, name, label, name))
		}
		available := map[string]bool{}
		deployments, _ := lookup(class, "spec", "workers", "machineDeployments").([]any)
		for _, v := range deployments {
			if m, ok := v.(map[string]any); ok {
				if c, ok := m["class"].(string); ok {
					available[c] = true
				}
			}
		}
		seen := map[string]bool{}
		workers, _ := lookup(cluster, "spec", "topology", "workers", "machineDeployments").([]any)
		var availableNames []string
		for c := range available {
			availableNames = append(availableNames, c)
		}
		sort.Strings(availableNames)
		for index, v := range workers {
			m, _ := v.(map[string]any)
			n, _ := m["name"].(string)
			c, _ := m["class"].(string)
			if seen[n] {
				issues = append(issues, fmt.Sprintf("%s: Cluster %s: spec.topology.workers.machineDeployments[%d].name %q is declared twice", item.path, name, index, n))
			}
			if !available[c] {
				issues = append(issues, fmt.Sprintf("%s: Cluster %s: spec.topology.workers.machineDeployments[%d].class %q is not declared by ClusterClass %s (classes: %s)", item.path, name, index, c, className, strings.Join(availableNames, ", ")))
			}
			seen[n] = true
		}
	}
	if len(issues) != 0 {
		return issues
	}
	return nil
}

// CheckTopology validates core CAPI topology and selected configuration fields.
// This is one layer; callers must not treat it as full schema validation.
func CheckTopology(paths []string, name string, cl config.Cluster, lock []byte) error {
	var locked struct {
		Kubernetes struct {
			Version string `yaml:"version"`
		} `yaml:"kubernetes"`
	}
	if err := yaml.Unmarshal(lock, &locked); err != nil {
		return err
	}
	if locked.Kubernetes.Version == "" {
		return fmt.Errorf("lock kubernetes.version missing")
	}
	objs, err := loadObjects(paths)
	if err != nil {
		return err
	}
	classes := map[string]bool{}
	var clusters []map[string]any
	for _, o := range objs {
		kind, _ := o["kind"].(string)
		n, _ := lookup(o, "metadata", "name").(string)
		switch kind {
		case "ClusterClass":
			ns, _ := lookup(o, "metadata", "namespace").(string)
			classes[ns+"/"+n] = true
			for _, path := range [][]string{{"spec", "infrastructure", "templateRef"}, {"spec", "controlPlane", "templateRef"}, {"spec", "workers", "machineDeployments"}} {
				if lookup(o, path...) == nil {
					return fmt.Errorf("ClusterClass %s missing %s", n, strings.Join(path, "."))
				}
			}
		case "Cluster":
			clusters = append(clusters, o)
		case "HypervisorClusterTemplate", "HypervisorControlPlaneTemplate", "HypervisorMachineTemplate", "HypervisorConfigTemplate":
			if lookup(o, "spec", "template", "spec") == nil {
				return fmt.Errorf("%s %s missing spec.template.spec", kind, n)
			}
		}
	}
	if cl.CAPIName != "" {
		name = cl.CAPIName
	}
	var cluster map[string]any
	for _, o := range clusters {
		n, _ := lookup(o, "metadata", "name").(string)
		if n == name {
			if cluster != nil {
				return fmt.Errorf("duplicate Cluster %s", name)
			}
			cluster = o
		}
	}
	if cluster == nil {
		return fmt.Errorf("cluster %s not found", name)
	}
	ns, _ := lookup(cluster, "metadata", "namespace").(string)
	if ns != "" && ns != cl.Namespace {
		return fmt.Errorf("cluster namespace mismatch")
	}
	class, _ := lookup(cluster, "spec", "topology", "classRef", "name").(string)
	if class == "" || !classes[cl.Namespace+"/"+class] {
		return fmt.Errorf("cluster class reference unresolved")
	}
	version, _ := lookup(cluster, "spec", "topology", "version").(string)
	if version == "" || version != cl.KubernetesVersion || version != locked.Kubernetes.Version {
		return fmt.Errorf("cluster Kubernetes version mismatch")
	}
	replicas, ok := integer(lookup(cluster, "spec", "topology", "controlPlane", "replicas"))
	if !ok || replicas != 1 {
		return fmt.Errorf("control plane replicas mismatch")
	}
	deployments, ok := lookup(cluster, "spec", "topology", "workers", "machineDeployments").([]any)
	if !ok {
		return fmt.Errorf("worker deployments missing")
	}
	expected := map[string]config.Worker{}
	for _, w := range cl.Workers {
		expected[w.Name] = w
	}
	seen := map[string]bool{}
	for _, item := range deployments {
		m, ok := item.(map[string]any)
		if !ok {
			return fmt.Errorf("invalid worker deployment")
		}
		n, _ := m["name"].(string)
		class, _ := m["class"].(string)
		replicas, ok := integer(m["replicas"])
		w, exists := expected[n]
		if !exists || seen[n] || class != w.Class || !ok || uint64(replicas) != uint64(w.Replicas) {
			return fmt.Errorf("worker deployment mismatch %s", n)
		}
		seen[n] = true
	}
	if len(seen) != len(expected) {
		return fmt.Errorf("configured worker missing")
	}
	return nil
}

// CheckTemplates checks the selected ClusterClass's network, image and machine
// template values against the configured cluster and lock.
func CheckTemplates(paths []string, name string, cl config.Cluster, baseImage string, lock []byte) error {
	objs, err := loadSourcedObjects(paths)
	if err != nil {
		return err
	}
	var version struct {
		Kubernetes struct {
			Version string `yaml:"version"`
		} `yaml:"kubernetes"`
	}
	if err = yaml.Unmarshal(lock, &version); err != nil {
		return err
	}
	configKey := name
	if cl.CAPIName != "" {
		name = cl.CAPIName
	}
	var cluster map[string]any
	byKind := map[string]map[string]map[string]any{}
	sources := map[string]string{}
	for _, item := range objs {
		o := item.object
		kind, _ := o["kind"].(string)
		n, _ := lookup(o, "metadata", "name").(string)
		if byKind[kind] == nil {
			byKind[kind] = map[string]map[string]any{}
		}
		ns, _ := lookup(o, "metadata", "namespace").(string)
		byKind[kind][ns+"/"+n] = o
		sources[kind+"/"+ns+"/"+n] = item.path
		if kind == "Cluster" && n == name && (ns == "" || ns == cl.Namespace) {
			cluster = o
		}
	}
	if cluster == nil {
		return fmt.Errorf("cluster %s not found", name)
	}
	className, _ := lookup(cluster, "spec", "topology", "classRef", "name").(string)
	class := byKind["ClusterClass"][cl.Namespace+"/"+className]
	if class == nil {
		return fmt.Errorf("ClusterClass not found")
	}
	infraName, _ := lookup(class, "spec", "infrastructure", "templateRef", "name").(string)
	infra := byKind["HypervisorClusterTemplate"][cl.Namespace+"/"+infraName]
	if infra == nil {
		return fmt.Errorf("cluster infrastructure template missing")
	}
	for _, field := range []struct{ key, want string }{{"cidr", cl.Network.CIDR}, {"gateway", cl.Network.Gateway}, {"dnsIP", cl.Network.DNS}, {"bridgeName", cl.Network.BridgeName}, {"natTable", cl.Network.NATTable}} {
		got, _ := lookup(infra, "spec", "template", "spec", "network", field.key).(string)
		if got != field.want {
			return fmt.Errorf("network %s mismatch", field.key)
		}
	}
	if cl.Network.DNS != cl.Network.Gateway {
		return fmt.Errorf("network dnsIP must match gateway")
	}
	images, ok := lookup(infra, "spec", "template", "spec", "images").([]any)
	if !ok || len(images) == 0 {
		return fmt.Errorf("images missing")
	}
	var issues Issues
	for index, v := range images {
		m, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("invalid image")
		}
		image, _ := m["path"].(string)
		ver, _ := m["version"].(string)
		source := sources["HypervisorClusterTemplate/"+cl.Namespace+"/"+infraName]
		if filepath.Base(image) != filepath.Base(baseImage) {
			issues = append(issues, fmt.Sprintf("%s: HypervisorClusterTemplate %s: spec.template.spec.images[%d].path is %q, whose base name %q does not match global.base_image %q", source, infraName, index, image, filepath.Base(image), baseImage))
		}
		if ver != version.Kubernetes.Version {
			issues = append(issues, fmt.Sprintf("%s: HypervisorClusterTemplate %s: spec.template.spec.images[%d].version is %q but versions.lock.yaml pins kubernetes.version %s", source, infraName, index, ver, version.Kubernetes.Version))
		}
	}
	checkMachine := func(template, configuredAt string, want config.Machine) error {
		o := byKind["HypervisorMachineTemplate"][cl.Namespace+"/"+template]
		if o == nil {
			return fmt.Errorf("machine template %s missing", template)
		}
		for _, field := range []struct {
			key   string
			value uint64
		}{{"cpu", uint64(want.CPU)}, {"ram", want.RAM}, {"disk", want.Disk}} {
			got, ok := integer(lookup(o, "spec", "template", "spec", field.key))
			if !ok || uint64(got) != field.value {
				rendered := "missing"
				if ok {
					rendered = fmt.Sprint(got)
				}
				issues = append(issues, fmt.Sprintf("%s: HypervisorMachineTemplate %s: spec.template.spec.%s is %s but %s configures %s %d", sources["HypervisorMachineTemplate/"+cl.Namespace+"/"+template], template, field.key, rendered, configuredAt, field.key, field.value))
			}
		}
		return nil
	}
	control, _ := lookup(class, "spec", "controlPlane", "machineInfrastructure", "templateRef", "name").(string)
	if err = checkMachine(control, "clusters."+configKey+".control_plane", cl.ControlPlane); err != nil {
		return err
	}
	deployments, ok := lookup(class, "spec", "workers", "machineDeployments").([]any)
	if !ok {
		return fmt.Errorf("worker classes missing")
	}
	classTemplates := map[string]string{}
	for _, item := range deployments {
		m, ok := item.(map[string]any)
		if !ok {
			return fmt.Errorf("invalid worker class")
		}
		key, _ := m["class"].(string)
		template, _ := lookup(m, "infrastructure", "templateRef", "name").(string)
		if key == "" || template == "" || classTemplates[key] != "" {
			return fmt.Errorf("invalid or duplicate worker class")
		}
		classTemplates[key] = template
	}
	for _, w := range cl.Workers {
		if err = checkMachine(classTemplates[w.Class], "clusters."+configKey+".workers["+w.Name+"]", w.Machine); err != nil {
			return err
		}
	}
	if len(issues) != 0 {
		return issues
	}
	return nil
}

// CheckSchemas validates required fields of the supported CAPI object kinds.
func CheckSchemas(paths []string) error {
	objs, err := loadSourcedObjects(paths)
	if err != nil {
		return err
	}
	for _, item := range objs {
		o := item.object
		kind, _ := o["kind"].(string)
		n, _ := lookup(o, "metadata", "name").(string)
		fail := func(field string) error { return fmt.Errorf("%s %s: invalid or missing %s", kind, n, field) }
		switch kind {
		case "ClusterClass":
			if machine := lookup(o, "spec", "controlPlane", "machineInfrastructure"); machine != nil {
				for _, field := range []string{"kind", "name"} {
					if !nonempty(lookup(o, "spec", "controlPlane", "machineInfrastructure", "templateRef", field)) {
						return fail("spec.controlPlane.machineInfrastructure.templateRef." + field)
					}
				}
			}
			checkVersion := func(ref any) error {
				m, _ := ref.(map[string]any)
				if v, ok := m["apiVersion"].(string); ok && strings.TrimSpace(v) == "" {
					return fail("templateRef.apiVersion")
				}
				return nil
			}
			for _, p := range [][]string{{"spec", "infrastructure", "templateRef"}, {"spec", "controlPlane", "templateRef"}, {"spec", "controlPlane", "machineInfrastructure", "templateRef"}} {
				if err := checkVersion(lookup(o, p...)); err != nil {
					return err
				}
			}
			for _, p := range [][]string{{"spec", "infrastructure", "templateRef", "kind"}, {"spec", "infrastructure", "templateRef", "name"}, {"spec", "controlPlane", "templateRef", "kind"}, {"spec", "controlPlane", "templateRef", "name"}} {
				if !nonempty(lookup(o, p...)) {
					return fail(strings.Join(p, "."))
				}
			}
			workers, ok := lookup(o, "spec", "workers", "machineDeployments").([]any)
			if !ok || len(workers) == 0 {
				return fail("spec.workers.machineDeployments")
			}
			for _, w := range workers {
				m, ok := w.(map[string]any)
				if !ok || !nonempty(m["class"]) || !nonempty(lookup(m, "bootstrap", "templateRef", "kind")) || !nonempty(lookup(m, "bootstrap", "templateRef", "name")) || !nonempty(lookup(m, "infrastructure", "templateRef", "kind")) || !nonempty(lookup(m, "infrastructure", "templateRef", "name")) {
					return fail("worker class references")
				}
				for _, field := range []string{"bootstrap", "infrastructure"} {
					if err := checkVersion(lookup(m, field, "templateRef")); err != nil {
						return err
					}
				}
			}
		case "Cluster":
			if !nonempty(lookup(o, "spec", "topology", "classRef", "name")) || !nonempty(lookup(o, "spec", "topology", "version")) {
				return fail("cluster topology or selector label")
			}
			if _, ok := integer(lookup(o, "spec", "topology", "controlPlane", "replicas")); !ok {
				return Issues{fmt.Sprintf("%s: Cluster %s: spec.topology.controlPlane.replicas must be an integer", item.path, n)}
			}
			workers, ok := lookup(o, "spec", "topology", "workers", "machineDeployments").([]any)
			if !ok {
				return fail("worker deployments")
			}
			for _, w := range workers {
				m, ok := w.(map[string]any)
				if !ok || !nonempty(m["name"]) || !nonempty(m["class"]) {
					return fail("worker identity")
				}
				if _, ok := integer(m["replicas"]); !ok {
					return fail("worker replicas")
				}
			}
		case "ClusterResourceSet":
			labels, ok := lookup(o, "spec", "clusterSelector", "matchLabels").(map[string]any)
			if !ok || len(labels) == 0 {
				return fail("clusterSelector.matchLabels")
			}
			resources, ok := lookup(o, "spec", "resources").([]any)
			if !ok || len(resources) == 0 {
				return fail("resources")
			}
			for _, r := range resources {
				m, ok := r.(map[string]any)
				if !ok || !nonempty(m["kind"]) || !nonempty(m["name"]) {
					return fail("resource identity")
				}
			}
		case "HypervisorClusterTemplate":
			images, ok := lookup(o, "spec", "template", "spec", "images").([]any)
			if !ok || len(images) == 0 {
				return fail("images")
			}
			for _, v := range images {
				m, ok := v.(map[string]any)
				if !ok || !nonempty(m["version"]) || !nonempty(m["path"]) {
					return fail("image version or path")
				}
			}
			for _, k := range []string{"cidr", "gateway", "dnsIP", "bridgeName", "natTable"} {
				if !nonempty(lookup(o, "spec", "template", "spec", "network", k)) {
					return fail("network." + k)
				}
			}
		case "HypervisorControlPlaneTemplate":
			for _, k := range []string{"kind", "name"} {
				if !nonempty(lookup(o, "spec", "template", "spec", "machineTemplate", "spec", "infrastructureRef", k)) {
					return fail("infrastructureRef." + k)
				}
			}
		case "HypervisorMachineTemplate":
			for _, k := range []string{"cpu", "ram", "disk"} {
				n, ok := integer(lookup(o, "spec", "template", "spec", k))
				if !ok || n == 0 {
					name, _ := lookup(o, "metadata", "name").(string)
					return Issues{fmt.Sprintf("%s: HypervisorMachineTemplate %s: spec.template.spec.%s must be a positive integer", item.path, name, k)}
				}
			}
		case "HypervisorConfigTemplate":
			for _, k := range []string{"clusterName", "role"} {
				if !nonempty(lookup(o, "spec", "template", "spec", k)) {
					return fail(k)
				}
			}
		}
	}
	return nil
}

// CheckAddons validates ClusterResourceSet selectors and, when addonDir is
// supplied, requires referenced Secrets to exist in the manifest set or there.
func CheckAddons(paths []string, addonDir string) error {
	objs, err := loadObjects(paths)
	if err != nil {
		return err
	}
	var clusters []map[string]any
	secrets := map[string]bool{}
	for _, o := range objs {
		kind, _ := o["kind"].(string)
		n, _ := lookup(o, "metadata", "name").(string)
		if kind == "Cluster" {
			clusters = append(clusters, o)
		}
		if kind == "Secret" {
			secrets[n] = true
		}
	}
	if addonDir != "" {
		_ = filepath.WalkDir(addonDir, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil || entry.IsDir() {
				return nil
			}
			ext := filepath.Ext(entry.Name())
			if ext != ".yaml" && ext != ".yml" {
				return nil
			}
			other, err := loadObjects([]string{path})
			if err != nil {
				return nil
			}
			for _, o := range other {
				kind, _ := o["kind"].(string)
				if kind == "Secret" {
					n, _ := lookup(o, "metadata", "name").(string)
					secrets[n] = true
				}
			}
			return nil
		})
	}
	for _, set := range objs {
		kind, _ := set["kind"].(string)
		if kind != "ClusterResourceSet" {
			continue
		}
		if len(clusters) == 0 {
			if addonDir != "" {
				return fmt.Errorf("ClusterResourceSet has no Cluster")
			}
			continue
		}
		selector, ok := lookup(set, "spec", "clusterSelector", "matchLabels").(map[string]any)
		if !ok || len(selector) == 0 {
			return fmt.Errorf("invalid ClusterResourceSet selector")
		}
		matched := false
		for _, cluster := range clusters {
			labels, _ := lookup(cluster, "metadata", "labels").(map[string]any)
			ok := true
			for k, v := range selector {
				sv, isString := v.(string)
				lv, _ := labels[k].(string)
				if !isString || sv != lv {
					ok = false
					break
				}
			}
			if ok {
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Errorf("ClusterResourceSet selector matches no Cluster")
		}
		resources, _ := lookup(set, "spec", "resources").([]any)
		for _, v := range resources {
			resource, _ := v.(map[string]any)
			kind, _ := resource["kind"].(string)
			if kind == "Secret" && addonDir != "" {
				n, _ := resource["name"].(string)
				if !secrets[n] {
					return fmt.Errorf("referenced Secret %s is missing", n)
				}
			}
		}
	}
	return nil
}

// CheckImageFiles verifies explicitly referenced image files without writes.
type Issues []string

func (issues Issues) Error() string { return strings.Join(issues, "; ") }

func CheckImageFiles(paths []string, imageRoot string) error {
	var issues Issues
	for _, path := range paths {
		objs, err := loadObjects([]string{path})
		if err != nil {
			return err
		}
		for _, o := range objs {
			kind, _ := o["kind"].(string)
			if kind != "HypervisorClusterTemplate" {
				continue
			}
			images, _ := lookup(o, "spec", "template", "spec", "images").([]any)
			for index, v := range images {
				m, _ := v.(map[string]any)
				name, _ := m["path"].(string)
				if name == "" {
					return fmt.Errorf("image path missing")
				}
				var candidates []string
				if filepath.IsAbs(name) {
					candidates = append(candidates, name)
				}
				if imageRoot != "" {
					candidates = append(candidates, filepath.Join(imageRoot, filepath.Base(name)))
				}
				exists := false
				for _, p := range candidates {
					if st, e := os.Stat(p); e == nil && st.Mode().IsRegular() {
						exists = true
						break
					}
				}
				if !exists {
					object, _ := lookup(o, "metadata", "name").(string)
					issues = append(issues, fmt.Sprintf("%s: HypervisorClusterTemplate %s: spec.template.spec.images[%d].path %q does not exist on this host; run `k8labs image build` or point global.base_image at an existing image", path, object, index, name))
				}
			}
		}
	}
	if len(issues) != 0 {
		return issues
	}
	return nil
}
