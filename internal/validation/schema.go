package validation

import (
	"fmt"
	"strings"
)

func checkSchemaObject(m manifestDocument) []string {
	switch m.kind() {
	case kindClusterClass:
		return checkClusterClassSchema(m)
	case kindCluster:
		return checkClusterSchema(m)
	case "ClusterResourceSet":
		return checkClusterResourceSetSchema(m)
	case kindHypervisorClusterTemplate:
		return checkClusterTemplateSchema(m)
	case kindHypervisorControlPlaneTemplate:
		return checkControlPlaneTemplateSchema(m)
	case "HypervisorMachineTemplate":
		return checkMachineTemplateSchema(m)
	case "HypervisorConfigTemplate":
		return checkConfigTemplateSchema(m)
	default:
		return nil
	}
}

func schemaIssues(m manifestDocument) ManifestError {
	messages := checkSchemaObject(m)
	issues := make(ManifestError, 0, len(messages))

	for _, message := range messages {
		issues = append(issues, formatIssue(m.path, m.displayID(), message))
	}

	return issues
}

func requireSpec(m manifestDocument, issues *[]string) (map[string]any, bool) {
	value, present := m.value[specKey]
	if !present {
		*issues = append(*issues, "spec is missing")
		return nil, false
	}

	mapping, ok := value.(map[string]any)
	if !ok {
		*issues = append(*issues, "spec must be a mapping")
		return nil, false
	}

	return mapping, true
}

func requireTemplateRef(
	section any,
	sectionPresent bool,
	location string,
	issues *[]string,
) {
	if !sectionPresent {
		*issues = append(*issues, location+" is missing")
		return
	}

	sectionMap, _ := section.(map[string]any)

	reference, present := sectionMap["templateRef"]
	if !present {
		*issues = append(*issues, location+".templateRef is missing")
		return
	}

	referenceMap, _ := reference.(map[string]any)

	if apiVersion, ok := referenceMap["apiVersion"].(string); ok &&
		strings.TrimSpace(apiVersion) == "" {
		*issues = append(*issues, location+".templateRef.apiVersion is empty")
	}

	for _, field := range []string{fieldKind, nameKey} {
		if !isNonEmptyString(referenceMap[field]) {
			*issues = append(
				*issues,
				fmt.Sprintf("%s.templateRef.%s is missing or empty", location, field),
			)
		}
	}
}

func checkClusterClassSchema(m manifestDocument) []string {
	var issues []string

	spec, ok := requireSpec(m, &issues)
	if !ok {
		return issues
	}

	infrastructure, infrastructurePresent := spec[infrastructureRole]
	requireTemplateRef(infrastructure, infrastructurePresent, "spec.infrastructure", &issues)

	if controlPlane, exists := spec[fieldControlPlane]; exists {
		requireTemplateRef(controlPlane, true, "spec."+fieldControlPlane, &issues)

		if controlPlaneMap, ok := controlPlane.(map[string]any); ok {
			if machine, ok := controlPlaneMap["machineInfrastructure"]; ok {
				requireTemplateRef(machine, true, "spec.controlPlane.machineInfrastructure", &issues)
			}
		}
	} else {
		issues = append(issues, "spec.controlPlane is missing")
	}

	checkClusterClassWorkersSchema(spec, &issues)

	return issues
}

func checkClusterClassWorkersSchema(spec map[string]any, issues *[]string) {
	workers, exists := spec["workers"]
	if !exists {
		*issues = append(*issues, "spec.workers is missing")
		return
	}

	workersMap, ok := workers.(map[string]any)
	if !ok {
		*issues = append(*issues, "spec.workers must be a mapping")
		return
	}

	deploymentsValue, exists := workersMap["machineDeployments"]
	if !exists {
		*issues = append(*issues, "spec.workers.machineDeployments is missing")
		return
	}

	deployments, ok := deploymentsValue.([]any)
	if !ok {
		*issues = append(*issues, "spec.workers.machineDeployments must be a list")
		return
	}

	if len(deployments) == 0 {
		*issues = append(*issues, "spec.workers.machineDeployments must name at least one class")
	}

	for index, deployment := range deployments {
		checkClassDeploymentSchema(index, deployment, issues)
	}
}

func checkClassDeploymentSchema(index int, deployment any, issues *[]string) {
	mapping, _ := deployment.(map[string]any)
	location := fmt.Sprintf("spec.workers.machineDeployments[%d]", index)

	if !isNonEmptyString(mapping["class"]) {
		*issues = append(*issues, location+".class is missing or empty")
	}

	for _, field := range []string{"bootstrap", infrastructureRole} {
		value, exists := mapping[field]
		if exists {
			requireTemplateRef(value, true, location+"."+field, issues)
			continue
		}

		*issues = append(*issues, fmt.Sprintf("%s.%s is missing", location, field))
	}
}

func checkClusterSchema(m manifestDocument) []string {
	var issues []string

	spec, ok := requireSpec(m, &issues)
	if !ok {
		return issues
	}

	topology, ok := requireClusterTopology(spec, &issues)
	if !ok {
		return issues
	}

	checkClusterTopologySchemaFields(topology, &issues)

	if completed := checkClusterWorkersSchema(topology, &issues); !completed {
		return issues
	}

	if _, present := m.clusterNameLabel(); !present {
		issues = append(
			issues,
			"metadata.labels must set cluster.x-k8s.io/cluster-name so ClusterResourceSets can select this cluster",
		)
	}

	return issues
}

func requireClusterTopology(spec map[string]any, issues *[]string) (map[string]any, bool) {
	value, exists := spec["topology"]
	if !exists {
		*issues = append(*issues, "spec.topology is missing")
		return nil, false
	}

	topology, ok := value.(map[string]any)
	if !ok {
		*issues = append(*issues, "spec.topology must be a mapping")
		return nil, false
	}

	return topology, true
}

func checkClusterTopologySchemaFields(topology map[string]any, issues *[]string) {
	checkClassRefSchema(topology, issues)

	for _, field := range []string{"version", fieldControlPlane, "workers"} {
		if _, exists := topology[field]; !exists {
			*issues = append(*issues, "spec.topology."+field+" is missing")
		}
	}

	if controlPlane, exists := topology[fieldControlPlane]; exists {
		checkControlPlaneReplicasSchema(controlPlane, issues)
	}
}

func checkClassRefSchema(topology map[string]any, issues *[]string) {
	classRef, exists := topology["classRef"]
	if !exists {
		*issues = append(*issues, "spec.topology.classRef.name is missing")
		return
	}

	if !isNonEmptyString(lookupValue(classRef, nameKey)) {
		*issues = append(*issues, "spec.topology.classRef.name is missing or empty")
	}
}

func checkControlPlaneReplicasSchema(controlPlane any, issues *[]string) {
	replicas, present := lookupValuePresent(controlPlane, "replicas")
	if !present {
		*issues = append(*issues, "spec.topology.controlPlane.replicas is missing")
		return
	}

	if _, ok := integer(replicas); !ok {
		*issues = append(*issues, "spec.topology.controlPlane.replicas must be an integer")
	}
}

func checkClusterWorkersSchema(topology map[string]any, issues *[]string) bool {
	workers, exists := topology["workers"]
	if !exists {
		return true
	}

	deploymentsValue, present := lookupValuePresent(workers, "machineDeployments")
	if !present {
		*issues = append(*issues, "spec.topology.workers.machineDeployments is missing")
		return false
	}

	deployments, ok := deploymentsValue.([]any)
	if !ok {
		*issues = append(*issues, "spec.topology.workers.machineDeployments must be a list")
		return false
	}

	for index, deployment := range deployments {
		checkClusterDeploymentSchema(index, deployment, issues)
	}

	return true
}

func checkClusterDeploymentSchema(index int, deployment any, issues *[]string) {
	mapping, _ := deployment.(map[string]any)
	location := fmt.Sprintf("spec.topology.workers.machineDeployments[%d]", index)

	for _, field := range []string{nameKey, "class"} {
		if !isNonEmptyString(mapping[field]) {
			*issues = append(
				*issues,
				fmt.Sprintf("%s.%s is missing or empty", location, field),
			)
		}
	}

	if _, ok := integer(mapping["replicas"]); !ok {
		*issues = append(*issues, location+".replicas must be an integer")
	}
}

func checkClusterResourceSetSchema(m manifestDocument) []string {
	var issues []string

	spec, ok := requireSpec(m, &issues)
	if !ok {
		return issues
	}

	checkResourceSetSelectorSchema(spec, &issues)

	resourcesValue, exists := spec["resources"]
	if !exists {
		issues = append(issues, "spec.resources is missing")
		return issues
	}

	resources, ok := resourcesValue.([]any)
	if !ok {
		issues = append(issues, "spec.resources must be a list")
		return issues
	}

	if len(resources) == 0 {
		issues = append(issues, "spec.resources must name at least one resource Secret")
	}

	for index, resource := range resources {
		checkResourceSetResourceSchema(index, resource, &issues)
	}

	return issues
}

func checkResourceSetSelectorSchema(spec map[string]any, issues *[]string) {
	selectorValue, exists := spec["clusterSelector"]
	if !exists {
		*issues = append(*issues, "spec.clusterSelector is missing")
		return
	}

	selector, ok := selectorValue.(map[string]any)
	if !ok {
		*issues = append(*issues, "spec.clusterSelector must be a mapping")
		return
	}

	labels, ok := selector["matchLabels"].(map[string]any)
	if !ok || len(labels) == 0 {
		*issues = append(*issues, "spec.clusterSelector.matchLabels must name at least one label")
	}
}

func checkResourceSetResourceSchema(index int, resource any, issues *[]string) {
	mapping, _ := resource.(map[string]any)

	for _, field := range []string{fieldKind, nameKey} {
		if !isNonEmptyString(mapping[field]) {
			*issues = append(
				*issues,
				fmt.Sprintf("spec.resources[%d].%s is missing or empty", index, field),
			)
		}
	}
}

func checkClusterTemplateSchema(m manifestDocument) []string {
	var issues []string

	if _, ok := requireSpec(m, &issues); !ok {
		return issues
	}

	spec, ok := lookupSpecMapping(m, "spec.template.spec", &issues)
	if !ok {
		return issues
	}

	if !checkClusterTemplateImagesSchema(spec, &issues) {
		return issues
	}

	checkClusterTemplateNetworkSchema(spec, &issues)

	return issues
}

func checkClusterTemplateImagesSchema(spec map[string]any, issues *[]string) bool {
	imagesValue, exists := spec["images"]
	if !exists {
		*issues = append(*issues, "spec.template.spec.images is missing")
		return false
	}

	images, ok := imagesValue.([]any)
	if !ok {
		*issues = append(*issues, "spec.template.spec.images must be a list")
		return false
	}

	if len(images) == 0 {
		*issues = append(*issues, "spec.template.spec.images must name at least one image")
	}

	for index, image := range images {
		mapping, _ := image.(map[string]any)
		for _, field := range []string{"version", "path"} {
			if !isNonEmptyString(mapping[field]) {
				*issues = append(
					*issues,
					fmt.Sprintf("spec.template.spec.images[%d].%s is missing or empty", index, field),
				)
			}
		}
	}

	return true
}

func checkClusterTemplateNetworkSchema(spec map[string]any, issues *[]string) {
	networkValue, exists := spec["network"]
	if !exists {
		*issues = append(*issues, "spec.template.spec.network is missing")
		return
	}

	network, _ := networkValue.(map[string]any)
	for _, field := range []string{"cidr", "gateway", "dnsIP", "bridgeName", "natTable"} {
		if !isNonEmptyString(network[field]) {
			*issues = append(
				*issues,
				fmt.Sprintf("spec.template.spec.network.%s is missing or empty", field),
			)
		}
	}
}

func checkControlPlaneTemplateSchema(m manifestDocument) []string {
	var issues []string

	if _, ok := requireSpec(m, &issues); !ok {
		return issues
	}

	spec, ok := lookupSpecMapping(m, "spec.template.spec", &issues)
	if !ok {
		return issues
	}

	machineValue, exists := spec["machineTemplate"]
	if !exists {
		issues = append(issues, "spec.template.spec.machineTemplate is missing")
		return issues
	}

	reference, present := lookupPathValue(machineValue, "spec.infrastructureRef")
	if !present {
		issues = append(
			issues,
			"spec.template.spec.machineTemplate.spec.infrastructureRef is missing",
		)

		return issues
	}

	mapping, _ := reference.(map[string]any)
	for _, field := range []string{fieldKind, nameKey} {
		if !isNonEmptyString(mapping[field]) {
			issues = append(
				issues,
				fmt.Sprintf(
					"spec.template.spec.machineTemplate.spec.infrastructureRef.%s is missing or empty",
					field,
				),
			)
		}
	}

	return issues
}

func checkMachineTemplateSchema(m manifestDocument) []string {
	var issues []string

	if _, ok := requireSpec(m, &issues); !ok {
		return issues
	}

	spec, ok := lookupSpecMapping(m, "spec.template.spec", &issues)
	if !ok {
		return issues
	}

	for _, field := range []string{"cpu", "ram", "disk"} {
		value, ok := integer(spec[field])
		if !ok || value <= 0 {
			issues = append(
				issues,
				fmt.Sprintf("spec.template.spec.%s must be a positive integer", field),
			)
		}
	}

	return issues
}

func checkConfigTemplateSchema(m manifestDocument) []string {
	var issues []string

	if _, ok := requireSpec(m, &issues); !ok {
		return issues
	}

	spec, ok := lookupSpecMapping(m, "spec.template.spec", &issues)
	if !ok {
		return issues
	}

	for _, field := range []string{"clusterName", "role"} {
		if !isNonEmptyString(spec[field]) {
			issues = append(
				issues,
				fmt.Sprintf("spec.template.spec.%s is missing or empty", field),
			)
		}
	}

	return issues
}

func lookupSpecMapping(m manifestDocument, path string, issues *[]string) (map[string]any, bool) {
	value, present := lookupPathValue(m.value, path)
	if !present {
		*issues = append(*issues, path+" is missing")
		return nil, false
	}

	mapping, ok := value.(map[string]any)
	if !ok {
		*issues = append(*issues, path+" must be a mapping")
		return nil, false
	}

	return mapping, true
}

func lookupValue(value any, key string) any {
	mapping, _ := value.(map[string]any)
	return mapping[key]
}

func lookupValuePresent(value any, key string) (any, bool) {
	mapping, ok := value.(map[string]any)
	if !ok {
		return nil, false
	}

	result, exists := mapping[key]

	return result, exists
}

func isNonEmptyString(value any) bool {
	text, ok := value.(string)
	return ok && strings.TrimSpace(text) != ""
}
