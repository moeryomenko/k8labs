package lockfile

import (
	"fmt"

	"go.yaml.in/yaml/v3"
)

type schemaKeyShape struct {
	fields map[string]*schemaKeyShape
	list   *schemaKeyShape
}

func lockDocumentShape() *schemaKeyShape {
	leaf := &schemaKeyShape{}
	fields := func(values map[string]*schemaKeyShape) *schemaKeyShape {
		return &schemaKeyShape{fields: values}
	}
	list := func(item *schemaKeyShape) *schemaKeyShape {
		return &schemaKeyShape{list: item}
	}
	artifact := fields(map[string]*schemaKeyShape{
		idKey: leaf, cachePathKey: leaf, sha256Key: leaf, urlKey: leaf,
		componentKey: leaf, versionKey: leaf,
	})
	rpm := fields(map[string]*schemaKeyShape{idKey: leaf, urlKey: leaf, sha256Key: leaf})
	kernel := fields(map[string]*schemaKeyShape{
		stockKey: fields(map[string]*schemaKeyShape{
			versionKey: leaf, sourceKey: leaf, rpmsKey: list(rpm),
		}),
		customKey: fields(map[string]*schemaKeyShape{
			versionKey: leaf, "source_commit": leaf, "source_describe": leaf,
			"base_config": leaf, "base_config_sha256": leaf, "config_fragment": leaf,
		}),
	})
	plugin := fields(map[string]*schemaKeyShape{
		repositoryKey: leaf, commitKey: leaf, statusKey: leaf,
	})

	return fields(map[string]*schemaKeyShape{
		"schema_version": leaf,
		platformKey:      leaf,
		fedoraKey: fields(map[string]*schemaKeyShape{
			releaseKey: leaf, kernelKey: leaf,
		}),
		"kernel_comparison": kernel,
		kubernetesLabel: fields(map[string]*schemaKeyShape{
			versionKey: leaf, criOKey: leaf, crunKey: leaf, cniPluginsKey: leaf,
		}),
		ciliumKey: fields(map[string]*schemaKeyShape{
			versionKey: leaf, gatewayAPIKey: leaf,
		}),
		clusterAPIKey: fields(map[string]*schemaKeyShape{versionKey: leaf}),
		certManagerKey: fields(map[string]*schemaKeyShape{
			versionKey: leaf,
			manifestKey: fields(map[string]*schemaKeyShape{
				urlKey: leaf, sha256Key: leaf,
			}),
		}),
		providerKey: fields(map[string]*schemaKeyShape{
			versionKey: leaf, commitKey: leaf,
			sourceKey: fields(map[string]*schemaKeyShape{urlKey: leaf, sha256Key: leaf}),
			imageKey:  fields(map[string]*schemaKeyShape{referenceKey: leaf, platformKey: leaf}),
		}),
		ociImagesKey: list(fields(map[string]*schemaKeyShape{
			idKey: leaf, cachePathKey: leaf, referenceKey: leaf, platformKey: leaf,
		})),
		artifactsGroup:      list(artifact),
		guestArtifactsGroup: list(artifact),
		upgradeMatrixKey: list(fields(map[string]*schemaKeyShape{
			kubernetesLabel: leaf, kubeletArtifactField: leaf, controlPlaneArtifactField: leaf,
			criOKey: leaf, criOArtifactField: leaf,
		})),
		kindKey: fields(map[string]*schemaKeyShape{
			versionKey: leaf, nodeImageKey: leaf,
		}),
		packerKey:          fields(map[string]*schemaKeyShape{versionKey: leaf}),
		cloudHypervisorKey: fields(map[string]*schemaKeyShape{versionKey: leaf}),
		pluginsKey: fields(map[string]*schemaKeyShape{
			cloudHypervisorKey: plugin, systemdExtKey: plugin,
		}),
		imagesKey: fields(map[string]*schemaKeyShape{
			policyKey: leaf, offlineModeKey: leaf,
		}),
	})
}

func validateSchemaMappingKeys(raw []byte) error {
	document, err := decodeSingleYAMLDocument(raw)
	if err != nil {
		return nil
	}

	return checkSchemaShape(document, lockDocumentShape())
}

func checkSchemaShape(node *yaml.Node, shape *schemaKeyShape) error {
	node = resolveSchemaNode(node)
	if node == nil || shape == nil {
		return nil
	}

	if shape.list != nil {
		return checkSchemaList(node, shape.list)
	}

	if shape.fields == nil {
		return nil
	}

	return checkSchemaFields(node, shape.fields)
}

func checkSchemaList(node *yaml.Node, itemShape *schemaKeyShape) error {
	if node.Kind != yaml.SequenceNode {
		return nil
	}

	for _, item := range node.Content {
		if err := checkSchemaShape(item, itemShape); err != nil {
			return err
		}
	}

	return nil
}

func checkSchemaFields(node *yaml.Node, fields map[string]*schemaKeyShape) error {
	if node.Kind != yaml.MappingNode {
		return nil
	}

	for index := 0; index+1 < len(node.Content); index += 2 {
		keyNode, valueNode := node.Content[index], node.Content[index+1]

		keyNode = resolveSchemaNode(keyNode)
		if keyNode == nil || !schemaStringKey(keyNode) {
			return fmt.Errorf("invalid lock mapping key")
		}

		child, ok := fields[keyNode.Value]
		if !ok {
			continue
		}

		if err := checkSchemaShape(valueNode, child); err != nil {
			return err
		}
	}

	return nil
}

func schemaStringKey(node *yaml.Node) bool {
	if node.Kind != yaml.ScalarNode {
		return false
	}

	switch node.Tag {
	case "!!int", "!!bool", "!!null", "!!float":
		return false
	default:
		return true
	}
}

func resolveSchemaNode(node *yaml.Node) *yaml.Node {
	for node != nil {
		if node.Kind == yaml.DocumentNode {
			if len(node.Content) == 0 {
				return nil
			}

			node = node.Content[0]

			continue
		}

		if node.Kind != yaml.AliasNode {
			return node
		}

		node = node.Alias
	}

	return nil
}
