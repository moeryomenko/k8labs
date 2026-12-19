package lockfile

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// CheckSchema verifies the lock document field types required by the legacy schema.
func CheckSchema(document map[string]any) error {
	if document == nil {
		return fmt.Errorf("lock must contain a mapping")
	}

	if _, ok := lockUint(document["schema_version"]); !ok {
		return fmt.Errorf("schema_version must be an unsigned integer")
	}

	if err := checkRequiredGroups(document); err != nil {
		return err
	}

	if err := checkOptionalPlatform(document); err != nil {
		return err
	}

	if err := checkKernelSchema(document); err != nil {
		return err
	}

	if err := checkOCIImagesSchema(document); err != nil {
		return err
	}

	if err := checkArtifactsSchema(document); err != nil {
		return err
	}

	if err := checkMatrixSchema(document); err != nil {
		return err
	}

	if err := checkPluginsSchema(document); err != nil {
		return err
	}

	return checkImagesSchema(document)
}

func checkRequiredGroups(document map[string]any) error {
	groups := []struct {
		key    string
		fields []string
	}{
		{fedoraKey, []string{releaseKey, kernelKey}},
		{kubernetesLabel, []string{versionKey, criOKey, crunKey, cniPluginsKey}},
		{ciliumKey, []string{versionKey, gatewayAPIKey}},
		{clusterAPIKey, []string{versionKey}},
		{kindKey, []string{versionKey, nodeImageKey}},
		{packerKey, []string{versionKey}},
		{cloudHypervisorKey, []string{versionKey}},
	}
	for _, group := range groups {
		if err := checkRequiredStrings(document, group.key, group.fields...); err != nil {
			return err
		}
	}

	return checkNestedRequiredGroups(document)
}

func checkNestedRequiredGroups(document map[string]any) error {
	cert, ok := document[certManagerKey].(map[string]any)
	if !ok {
		return fmt.Errorf("invalid cert_manager")
	}

	if err := checkStringFields(cert, true, versionKey); err != nil {
		return err
	}

	if err := checkNestedStrings(cert, manifestKey, urlKey, sha256Key); err != nil {
		return err
	}

	provider, ok := document[providerKey].(map[string]any)
	if !ok {
		return fmt.Errorf("invalid cluster_api_hypervisor")
	}

	if err := checkStringFields(provider, true, versionKey, commitKey); err != nil {
		return err
	}

	if err := checkNestedStrings(provider, sourceKey, urlKey, sha256Key); err != nil {
		return err
	}

	return checkNestedStrings(provider, imageKey, referenceKey, platformKey)
}

func checkRequiredStrings(parent map[string]any, key string, fields ...string) error {
	raw, exists := parent[key]
	if !exists {
		return fmt.Errorf("missing field `%s`", key)
	}

	mapping, ok := raw.(map[string]any)
	if !ok {
		return fmt.Errorf("invalid %s", key)
	}

	return checkStringFields(mapping, true, fields...)
}

func checkNestedStrings(parent map[string]any, key string, fields ...string) error {
	return checkRequiredStrings(parent, key, fields...)
}

func checkStringFields(mapping map[string]any, required bool, fields ...string) error {
	for _, key := range fields {
		value, exists := mapping[key]
		if !exists || value == nil {
			if required {
				return fmt.Errorf("missing field `%s`", key)
			}

			continue
		}

		if _, ok := value.(string); !ok {
			return fmt.Errorf("invalid field %s", key)
		}
	}

	return nil
}

func checkOptionalPlatform(document map[string]any) error {
	return checkStringFields(document, false, platformKey)
}

func checkKernelSchema(document map[string]any) error {
	raw, exists := document["kernel_comparison"]
	if !exists || raw == nil {
		return nil
	}

	kernel, ok := raw.(map[string]any)
	if !ok {
		return fmt.Errorf("invalid kernel_comparison")
	}

	stock, ok := kernel[stockKey].(map[string]any)
	if !ok {
		return fmt.Errorf("invalid kernel stock")
	}

	if err := checkStringFields(stock, true, versionKey, sourceKey); err != nil {
		return err
	}

	if err := checkRPMSchema(stock); err != nil {
		return err
	}

	custom, ok := kernel[customKey].(map[string]any)
	if !ok {
		return fmt.Errorf("invalid kernel custom")
	}

	return checkStringFields(custom, true,
		versionKey, "source_commit", "source_describe",
		"base_config", "base_config_sha256", "config_fragment")
}

func checkRPMSchema(stock map[string]any) error {
	raw, exists := stock[rpmsKey]
	if !exists || raw == nil {
		return nil
	}

	items, ok := raw.([]any)
	if !ok {
		return fmt.Errorf("invalid kernel rpms")
	}

	return checkListMapFields(items, []string{idKey, urlKey, sha256Key}, nil)
}

func checkOCIImagesSchema(document map[string]any) error {
	return checkNullableList(document, ociImagesKey, []string{idKey, cachePathKey, referenceKey, platformKey}, nil)
}

func checkArtifactsSchema(document map[string]any) error {
	for _, key := range []string{artifactsGroup, guestArtifactsGroup} {
		if err := checkNullableList(document, key, []string{idKey, cachePathKey, sha256Key, urlKey}, []string{componentKey, versionKey}); err != nil {
			return err
		}
	}

	return nil
}

func checkMatrixSchema(document map[string]any) error {
	return checkNullableList(document, upgradeMatrixKey,
		[]string{kubernetesLabel, kubeletArtifactField, controlPlaneArtifactField, criOKey, criOArtifactField}, nil)
}

func checkNullableList(document map[string]any, key string, required, optional []string) error {
	raw, exists := document[key]
	if !exists || raw == nil {
		return nil
	}

	items, ok := raw.([]any)
	if !ok {
		return fmt.Errorf("invalid %s", key)
	}

	for index := range items {
		item, ok := items[index].(map[string]any)
		if !ok {
			return fmt.Errorf("invalid %s item", key)
		}

		if err := checkStringFields(item, true, required...); err != nil {
			return err
		}

		if err := checkStringFields(item, false, optional...); err != nil {
			return err
		}
	}

	return nil
}

func checkListMapFields(items []any, required, optional []string) error {
	for index := range items {
		item, ok := items[index].(map[string]any)
		if !ok {
			return fmt.Errorf("invalid list item")
		}

		if err := checkStringFields(item, true, required...); err != nil {
			return err
		}

		if err := checkStringFields(item, false, optional...); err != nil {
			return err
		}
	}

	return nil
}

func checkPluginsSchema(document map[string]any) error {
	raw, exists := document[pluginsKey]
	if !exists || raw == nil {
		return nil
	}

	plugins, ok := raw.(map[string]any)
	if !ok {
		return fmt.Errorf("invalid plugins")
	}

	for _, key := range []string{cloudHypervisorKey, systemdExtKey} {
		if err := checkPlugin(plugins, key); err != nil {
			return err
		}
	}

	return nil
}

func checkPlugin(plugins map[string]any, key string) error {
	raw, exists := plugins[key]
	if !exists || raw == nil {
		return nil
	}

	plugin, ok := raw.(map[string]any)
	if !ok {
		return fmt.Errorf("invalid plugin %s", key)
	}

	if err := checkStringFields(plugin, true, repositoryKey); err != nil {
		return err
	}

	return checkStringFields(plugin, false, commitKey, statusKey)
}

func checkImagesSchema(document map[string]any) error {
	raw, exists := document[imagesKey]
	if !exists || raw == nil {
		return nil
	}

	images, ok := raw.(map[string]any)
	if !ok {
		return fmt.Errorf("invalid images")
	}

	if err := checkStringFields(images, true, policyKey); err != nil {
		return err
	}

	return checkStringFields(images, false, offlineModeKey)
}

func lockUint(value any) (uint64, bool) {
	switch number := value.(type) {
	case int:
		if number < 0 {
			return 0, false
		}

		return uint64(number), true
	case int64:
		if number < 0 {
			return 0, false
		}

		return uint64(number), true
	case uint64:
		return number, true
	case json.Number:
		text := number.String()
		if text == "" || strings.ContainsAny(text, "+-.eE") {
			return 0, false
		}

		parsed, err := strconv.ParseUint(text, 10, 64)

		return parsed, err == nil
	default:
		return 0, false
	}
}
