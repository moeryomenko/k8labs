package lockfile

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var (
	mutable = regexp.MustCompile(`(?i)(^|[/:@])(latest|main|master)($|[/:@])`)
	pinned  = regexp.MustCompile(`@sha256:[0-9a-f]{64}$`)
	digest  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	commit  = regexp.MustCompile(`^[0-9a-f]{40}$`)
	version = regexp.MustCompile(`^v1\.(\d+)\.(\d+)$`)
)

// Validate checks the operational v2 lock contract before it is consumed.
func Validate(raw []byte) error {
	canonical, err := Canonical(raw)
	if err != nil {
		return &ParseError{Err: err}
	}

	if err = validateSchemaMappingKeys(raw); err != nil {
		return &SchemaError{Err: err}
	}

	decoder := json.NewDecoder(bytes.NewReader(canonical))
	decoder.UseNumber()

	var m map[string]any
	if err = decoder.Decode(&m); err != nil || m == nil {
		return &SchemaError{Err: fmt.Errorf("lock must contain a mapping")}
	}

	if err = CheckSchema(m); err != nil {
		return &SchemaError{Err: err}
	}

	if problems := legacyProblems(m); len(problems) != 0 {
		return &ProblemsError{Problems: problems}
	}

	if err = validateOperational(m); err != nil {
		return &ProblemsError{Problems: []string{err.Error()}}
	}

	return nil
}

func validateOperational(m map[string]any) error {
	if err := validateLockVersions(m); err != nil {
		return err
	}

	if err := validateProvider(m); err != nil {
		return err
	}

	images, ok := m[ociImagesKey].([]any)
	if err := validateLockedImages(ok, images); err != nil {
		return err
	}

	artifacts, err := validateArtifacts(m)
	if err != nil {
		return err
	}

	return validateUpgradeMatrix(m, artifacts)
}

func validateProvider(m map[string]any) error {
	provider, ok := m[providerKey].(map[string]any)
	if !ok {
		return fmt.Errorf("invalid cluster_api_hypervisor")
	}

	switch provider[versionKey] {
	case "v0.3.17", "v0.3.19", "v0.3.22", "v0.3.23", "v0.3.24":
	default:
		return fmt.Errorf("cluster_api_hypervisor.version must be v0.3.17, v0.3.19, v0.3.22, v0.3.23 or v0.3.24")
	}

	v, ok := provider[commitKey].(string)
	if !ok || !commit.MatchString(v) {
		return fmt.Errorf("invalid provider commit")
	}

	return validateProviderSourceAndImage(provider)
}

func validateProviderSourceAndImage(provider map[string]any) error {
	source, ok := provider[sourceKey].(map[string]any)
	if !ok {
		return fmt.Errorf("invalid provider source")
	}

	sourceURL, ok := source[urlKey].(string)
	if err := validateProviderURL(ok, sourceURL); err != nil {
		return err
	}

	sourceDigest, ok := source[sha256Key].(string)
	if !ok || !digest.MatchString(sourceDigest) {
		return fmt.Errorf("invalid provider source sha256")
	}

	image, ok := provider[imageKey].(map[string]any)
	if !ok {
		return fmt.Errorf("invalid provider image")
	}

	ref, ok := image[referenceKey].(string)
	if !ok || !pinned.MatchString(ref) {
		return fmt.Errorf("provider image requires sha256 digest")
	}

	return nil
}

func validateArtifacts(m map[string]any) (map[string]map[string]any, error) {
	artifacts := map[string]map[string]any{}

	paths := map[string]bool{}
	for _, group := range []string{artifactsGroup, guestArtifactsGroup} {
		if err := validateArtifactGroup(m, group, artifacts, paths); err != nil {
			return nil, err
		}
	}

	return artifacts, nil
}

func validateArtifactGroup(
	m map[string]any,
	group string,
	artifacts map[string]map[string]any,
	paths map[string]bool,
) error {
	v, exists := m[group]
	if !exists && group == guestArtifactsGroup {
		return nil
	}

	list, ok := v.([]any)
	if !ok {
		return fmt.Errorf("lock.%s must be a list", group)
	}

	for _, a := range list {
		if err := validateArtifactItem(a, artifacts, paths); err != nil {
			return err
		}
	}

	return nil
}

func validateArtifactItem(a any, artifacts map[string]map[string]any, paths map[string]bool) error {
	item, ok := a.(map[string]any)
	if !ok {
		return fmt.Errorf("invalid artifact")
	}

	id, ok := item[idKey].(string)
	if !ok || strings.TrimSpace(id) == "" {
		return fmt.Errorf("invalid artifact id")
	}

	if artifacts[id] != nil {
		return fmt.Errorf("duplicate artifact id: %s", id)
	}

	path, ok := item[cachePathKey].(string)
	if err := validateArtifactPath(paths, ok, path); err != nil {
		return err
	}

	d, ok := item[sha256Key].(string)
	if !ok || !digest.MatchString(d) {
		return fmt.Errorf("invalid artifact sha256")
	}

	u, ok := item[urlKey].(string)
	if err := validateArtifactURL(item, ok, u); err != nil {
		return err
	}

	paths[path] = true
	artifacts[id] = item

	return nil
}

func validateArtifactPath(paths map[string]bool, ok bool, path string) error {
	if !ok || path == "" || filepath.IsAbs(path) || hasParent(path) {
		return fmt.Errorf("invalid relative path")
	}

	if paths[path] {
		return fmt.Errorf("duplicate artifact cache path: %s", path)
	}

	return nil
}

func validateProviderURL(ok bool, sourceURL string) error {
	parsedSource, sourceErr := url.Parse(sourceURL)
	if !ok || sourceErr != nil || parsedSource.Scheme != "https" || parsedSource.Host == "" || parsedSource.User != nil {
		return fmt.Errorf("provider source url must use HTTPS")
	}

	return nil
}

func validateUpgradeMatrix(m map[string]any, artifacts map[string]map[string]any) error {
	stages, ok := m[upgradeMatrixKey].([]any)
	if !ok || len(stages) == 0 {
		return fmt.Errorf("kubernetes_upgrade_matrix must be non-empty")
	}

	if err := validateUpgradeStages(artifacts, stages); err != nil {
		return err
	}

	last := stages[len(stages)-1].(map[string]any)

	kube := m[kubernetesLabel].(map[string]any)
	if last[kubernetesLabel] != kube[versionKey] || last[criOKey] != kube[criOKey] {
		return fmt.Errorf("last upgrade stage must match target")
	}

	return nil
}

func validateUpgradeStages(artifacts map[string]map[string]any, stages []any) error {
	previous := -1

	for _, v := range stages {
		stage, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("invalid upgrade stage")
		}

		k, kok := stage[kubernetesLabel].(string)
		c, cok := stage[criOKey].(string)

		n, nErr := validateUpgradeVersions(previous, k, kok, c, cok)
		if nErr != nil {
			return nErr
		}

		previous = n

		for field, component := range map[string]string{
			kubeletArtifactField:      "kubelet",
			controlPlaneArtifactField: "kubernetes-control-plane",
			criOArtifactField:         "cri-o",
		} {
			id, _ := stage[field].(string)
			a := artifacts[id]

			expected := k
			if field == criOArtifactField {
				expected = c
			}

			if a == nil || a[componentKey] != component || a[versionKey] != expected {
				return fmt.Errorf("invalid upgrade artifact %s", field)
			}
		}
	}

	return nil
}

func validateUpgradeVersions(previous int, k string, kok bool, c string, cok bool) (int, error) {
	km, cm := version.FindStringSubmatch(k), version.FindStringSubmatch(c)
	if !kok || !cok || km == nil || cm == nil {
		return 0, fmt.Errorf("invalid upgrade version")
	}

	if km[1] != cm[1] {
		return 0, fmt.Errorf("upgrade versions must use same minor")
	}

	n, parseErr := strconv.Atoi(km[1])
	if parseErr != nil {
		return 0, fmt.Errorf("invalid upgrade minor")
	}

	if previous >= 0 && n != previous+1 {
		return 0, fmt.Errorf("upgrade minors must be sequential")
	}

	return n, nil
}

func validateLockedImages(ok bool, images []any) error {
	if !ok {
		return fmt.Errorf("lock.oci_images must be a list")
	}

	for _, v := range images {
		item, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("invalid oci image")
		}

		ref, ok := item[referenceKey].(string)
		if !ok || !pinned.MatchString(ref) || item[platformKey] != lockedPlatform {
			return fmt.Errorf("invalid pinned oci image")
		}
	}

	return nil
}

func validateArtifactURL(item map[string]any, ok bool, u string) error {
	parsed, e := url.Parse(u)
	if !ok || e != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return fmt.Errorf("artifact url must use HTTPS")
	}

	for _, k := range []string{componentKey, versionKey} {
		if value, found := item[k]; found {
			s, ok := value.(string)
			if !ok || strings.TrimSpace(s) == "" {
				return fmt.Errorf("invalid artifact %s", k)
			}
		}
	}

	return nil
}

func validateLockVersions(m map[string]any) error {
	required := [][]string{
		{fedoraKey, kernelKey},
		{kubernetesLabel, versionKey},
		{kubernetesLabel, criOKey},
		{kubernetesLabel, crunKey},
		{ciliumKey, versionKey},
		{clusterAPIKey, versionKey},
		{kindKey, versionKey},
		{kindKey, nodeImageKey},
		{packerKey, versionKey},
		{cloudHypervisorKey, versionKey},
	}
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

	if err := rejectMutableReferences(m); err != nil {
		return err
	}

	if schemaVersion, ok := lockUint(m["schema_version"]); !ok || schemaVersion != 2 {
		return fmt.Errorf("lock.schema_version 2 is required")
	}

	kind := m[kindKey].(map[string]any)
	if !pinned.MatchString(kind[nodeImageKey].(string)) {
		return fmt.Errorf("kind.node_image must be pinned by a sha256 digest")
	}

	return nil
}

func rejectMutableReferences(m map[string]any) error {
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
	if err := walk(m); err != nil {
		return err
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
