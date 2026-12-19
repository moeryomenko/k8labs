package lockfile

import (
	"fmt"
	"path/filepath"
	"strings"
)

func legacyProblems(m map[string]any) []string {
	var problems []string

	schema, _ := lockUint(m["schema_version"])
	if schema != 2 {
		problems = append(problems, fmt.Sprintf(
			"schema_version %d is not supported; this build requires 2",
			schema,
		))
	}

	problems = appendLegacyNonEmpty(problems, m)
	problems = appendLegacyDigests(problems, m)
	problems = appendLegacyProvider(problems, m)
	problems = appendLegacyOCI(problems, m)
	artifactIDs := map[string]bool{}
	problems = appendLegacyArtifacts(problems, m, artifactIDs)
	problems = appendLegacyMatrix(problems, m, artifactIDs)

	return appendLegacyKernel(problems, m)
}

func appendLegacyNonEmpty(problems []string, m map[string]any) []string {
	for _, field := range []struct {
		location string
		value    string
	}{
		{"fedora.release", legacyString(m, fedoraKey, releaseKey)},
		{"fedora.kernel", legacyString(m, fedoraKey, kernelKey)},
		{"kubernetes.version", legacyString(m, kubernetesLabel, versionKey)},
		{"kubernetes.cri_o", legacyString(m, kubernetesLabel, criOKey)},
		{"kubernetes.crun", legacyString(m, kubernetesLabel, crunKey)},
		{"kubernetes.cni_plugins", legacyString(m, kubernetesLabel, cniPluginsKey)},
		{"cilium.version", legacyString(m, ciliumKey, versionKey)},
		{"cluster_api.version", legacyString(m, clusterAPIKey, versionKey)},
		{"cert_manager.version", legacyString(m, certManagerKey, versionKey)},
		{"kind.version", legacyString(m, kindKey, versionKey)},
		{"kind.node_image", legacyString(m, kindKey, nodeImageKey)},
		{"packer.version", legacyString(m, packerKey, versionKey)},
		{"cloud_hypervisor.version", legacyString(m, cloudHypervisorKey, versionKey)},
	} {
		if strings.TrimSpace(field.value) == "" {
			problems = append(problems, field.location+" must be a non-empty string")
		}
	}

	return problems
}

func appendLegacyDigests(problems []string, m map[string]any) []string {
	problems = appendLegacyDigest(
		problems,
		"kind.node_image",
		legacyString(m, kindKey, nodeImageKey),
	)

	return appendLegacyDigest(
		problems,
		"cluster_api_hypervisor.image.reference",
		legacyString(m, providerKey, imageKey, referenceKey),
	)
}

func appendLegacyDigest(problems []string, location, reference string) []string {
	const marker = "@sha256:"

	index := strings.LastIndex(reference, marker)
	if index < 0 {
		return append(problems, location+" must be pinned by a sha256 digest")
	}

	return appendLegacySHA256(problems, location+" digest", reference[index+len(marker):])
}

func appendLegacySHA256(problems []string, location, value string) []string {
	if len(value) != 64 || !legacyLowerHex(value) {
		return append(problems, location+" must be a lowercase hexadecimal SHA-256 digest")
	}

	return problems
}

func legacyLowerHex(value string) bool {
	for _, character := range value {
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
			return false
		}
	}

	return true
}

func appendLegacyProvider(problems []string, m map[string]any) []string {
	commit := legacyString(m, providerKey, commitKey)
	if len(commit) != 40 || !legacyLowerHex(commit) {
		problems = append(problems,
			"cluster_api_hypervisor.commit must be a full lowercase 40-character Git commit")
	}

	problems = appendLegacyURL(problems,
		"cluster_api_hypervisor.source.url",
		legacyString(m, providerKey, sourceKey, urlKey))

	problems = appendLegacySHA256(problems,
		"cluster_api_hypervisor.source.sha256",
		legacyString(m, providerKey, sourceKey, sha256Key))
	if legacyString(m, providerKey, imageKey, platformKey) != lockedPlatform {
		problems = append(problems,
			"cluster_api_hypervisor.image.platform must be linux/amd64")
	}

	problems = appendLegacyURL(problems,
		"cert_manager.manifest.url",
		legacyString(m, certManagerKey, manifestKey, urlKey))

	return appendLegacySHA256(problems,
		"cert_manager.manifest.sha256",
		legacyString(m, certManagerKey, manifestKey, sha256Key))
}

func appendLegacyURL(problems []string, location, value string) []string {
	if !strings.HasPrefix(value, "https://") || len(value) <= len("https://") {
		return append(problems, location+" must use HTTPS")
	}

	return problems
}

func appendLegacyOCI(problems []string, m map[string]any) []string {
	seen := map[string]bool{}

	for index, item := range legacyList(m, ociImagesKey) {
		location := fmt.Sprintf("oci_images[%d]", index)

		id := stringField(item, idKey)
		if seen[id] {
			problems = append(problems, "duplicate OCI image id: "+id)
		}

		seen[id] = true

		problems = appendLegacyDigest(problems, location+".reference", stringField(item, referenceKey))
		if stringField(item, platformKey) != lockedPlatform {
			problems = append(problems, location+".platform must be linux/amd64")
		}

		problems = appendLegacyRelativePath(problems, location+".cache_path", stringField(item, cachePathKey))
	}

	return problems
}

func appendLegacyRelativePath(problems []string, location, path string) []string {
	if strings.TrimSpace(path) == "" || filepath.IsAbs(path) || hasParent(path) {
		return append(problems, location+" must be a non-empty relative path that stays inside the cache")
	}

	return problems
}

func appendLegacyArtifacts(problems []string, m map[string]any, ids map[string]bool) []string {
	seenPaths := map[string]bool{}

	for _, group := range []string{artifactsGroup, guestArtifactsGroup} {
		for index, item := range legacyList(m, group) {
			location := fmt.Sprintf("%s[%d]", group, index)

			id := stringField(item, idKey)
			switch {
			case strings.TrimSpace(id) == "":
				problems = append(problems, location+".id must be a non-empty string")
			case ids[id]:
				problems = append(problems, "duplicate artifact id: "+id)
			default:
				ids[id] = true
			}

			path := stringField(item, cachePathKey)
			if seenPaths[path] {
				problems = append(problems, "duplicate artifact cache path: "+path)
			}

			seenPaths[path] = true
			problems = appendLegacyRelativePath(problems, location+".cache_path", path)
			problems = appendLegacySHA256(problems, location+".sha256", stringField(item, sha256Key))
			problems = appendLegacyURL(problems, location+".url", stringField(item, urlKey))
		}
	}

	return problems
}

func appendLegacyMatrix(problems []string, m map[string]any, ids map[string]bool) []string {
	for index, stage := range legacyList(m, upgradeMatrixKey) {
		location := fmt.Sprintf("kubernetes_upgrade_matrix[%d]", index)

		for _, field := range []string{kubeletArtifactField, controlPlaneArtifactField, criOArtifactField} {
			if !ids[stringField(stage, field)] {
				problems = append(problems,
					fmt.Sprintf("%s.%s must reference a locked artifact", location, field))
			}
		}

		if strings.TrimSpace(stringField(stage, kubernetesLabel)) == "" ||
			strings.TrimSpace(stringField(stage, criOKey)) == "" {
			problems = append(problems, location+" must name kubernetes and cri_o versions")
		}
	}

	return problems
}

func appendLegacyKernel(problems []string, m map[string]any) []string {
	raw, _ := m["kernel_comparison"].(map[string]any)
	if raw == nil {
		return problems
	}

	stock, _ := raw[stockKey].(map[string]any)
	if stock == nil {
		return problems
	}

	for index, rpm := range legacyList(stock, rpmsKey) {
		location := fmt.Sprintf("kernel_comparison.stock.rpms[%d]", index)
		problems = appendLegacyURL(problems, location+".url", stringField(rpm, urlKey))
		problems = appendLegacySHA256(problems, location+".sha256", stringField(rpm, sha256Key))
	}

	return problems
}

func legacyString(m map[string]any, keys ...string) string {
	current := any(m)
	for _, key := range keys {
		mapping, ok := current.(map[string]any)
		if !ok {
			return ""
		}

		current = mapping[key]
	}

	value, _ := current.(string)

	return value
}

func stringField(m map[string]any, key string) string {
	value, _ := m[key].(string)
	return value
}

func legacyList(m map[string]any, key string) []map[string]any {
	raw, _ := m[key].([]any)

	items := make([]map[string]any, 0, len(raw))
	for _, value := range raw {
		item, _ := value.(map[string]any)
		if item != nil {
			items = append(items, item)
		}
	}

	return items
}
