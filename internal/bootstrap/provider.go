package bootstrap

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"
)

var immutableImage = regexp.MustCompile(`^[^\s@]+@sha256:[0-9a-f]{64}$`)

func documents(raw []byte) ([]map[string]any, error) {
	dec := yaml.NewDecoder(bytes.NewReader(raw))

	var docs []map[string]any

	for {
		var m map[string]any

		err := dec.Decode(&m)
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			return nil, err
		}

		if m != nil {
			docs = append(docs, m)
		}
	}

	if len(docs) == 0 {
		return nil, errors.New("empty YAML")
	}

	return docs, nil
}

func encodeDocs(docs []map[string]any) ([]byte, error) {
	var b bytes.Buffer

	encoder := yaml.NewEncoder(&b)
	encoder.SetIndent(2)

	for _, doc := range docs {
		if err := encoder.Encode(doc); err != nil {
			return nil, err
		}
	}

	if err := encoder.Close(); err != nil {
		return nil, err
	}

	return b.Bytes(), nil
}

func mapping(m map[string]any, key string) (map[string]any, error) {
	v, ok := m[key].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("missing mapping %s", key)
	}

	return v, nil
}

func list(m map[string]any, key string) ([]any, error) {
	v, ok := m[key].([]any)
	if !ok {
		return nil, fmt.Errorf("missing list %s", key)
	}

	return v, nil
}

func replaceNamed(values []any, key, value string, addition map[string]any) ([]any, error) {
	out := make([]any, 0, len(values)+1)
	for _, v := range values {
		item, ok := v.(map[string]any)
		if !ok {
			return nil, errors.New("invalid named item")
		}

		if item[key] != value {
			out = append(out, item)
		}
	}

	return append(out, addition), nil
}

func validProviderPatching(image, address, serverName string) error {
	if !immutableImage.MatchString(image) || serverName != hypervisorAgentName {
		return errors.New("invalid pinned provider or server identity")
	}

	if _, err := safeAddress(address); err != nil {
		return err
	}

	return nil
}

func patchProviderWebhooks(hooks []map[string]any) (int, error) {
	matchedHooks := 0

	for _, doc := range hooks {
		matched, err := patchWebhookDocument(doc)
		if err != nil {
			return 0, err
		}

		matchedHooks += matched
	}

	return matchedHooks, nil
}

func patchWebhookDocument(doc map[string]any) (int, error) {
	kind := doc[fieldKind]
	if kind != "MutatingWebhookConfiguration" && kind != "ValidatingWebhookConfiguration" {
		return 0, nil
	}

	meta, err := mapping(doc, metadataLabel)
	if err != nil {
		return 0, err
	}

	annotations, ok := meta["annotations"].(map[string]any)
	if !ok {
		annotations = map[string]any{}
	}

	annotations["cert-manager.io/inject-ca-from"] = "hypervisor-system/hypervisor-webhook-serving"
	meta["annotations"] = annotations

	entries, err := list(doc, "webhooks")
	if err != nil {
		return 0, err
	}

	return patchWebhookEntries(entries)
}

func patchWebhookEntries(entries []any) (int, error) {
	matched := 0

	for _, v := range entries {
		entry, ok := v.(map[string]any)
		if !ok {
			return 0, errors.New("invalid webhook")
		}

		client, err := mapping(entry, "clientConfig")
		if err != nil {
			return 0, err
		}

		service, ok := client["service"].(map[string]any)
		if ok && service[nameKey] == "webhook-service" {
			service[fieldNamespace] = hypervisorNamespace
			matched++
		}
	}

	return matched, nil
}

// PatchProvider validates and transforms the pinned provider's deployment and
// webhooks in memory. It performs no filesystem or Kubernetes writes.
func PatchProvider(
	deployment, webhooks []byte,
	image, address, serverName string,
) (patchedDeployment, patchedWebhooks []byte, resultErr error) {
	if err := validProviderPatching(image, address, serverName); err != nil {
		return nil, nil, err
	}

	docs, err := documents(deployment)
	if err != nil {
		return nil, nil, err
	}

	hooks, err := documents(webhooks)
	if err != nil {
		return nil, nil, err
	}

	if err := patchProviderDeployment(image, address, serverName, docs); err != nil {
		return nil, nil, err
	}

	matchedHooks, err := patchProviderWebhooks(hooks)
	if err != nil {
		return nil, nil, err
	}

	if matchedHooks == 0 {
		return nil, nil, errors.New("provider webhook service missing")
	}

	first, err := encodeDocs(docs)
	if err != nil {
		return nil, nil, err
	}

	second, err := encodeDocs(hooks)
	if err != nil {
		return nil, nil, err
	}

	return first, second, nil
}

func patchProviderDeployment(image, address, serverName string, docs []map[string]any) error {
	count := 0

	for _, doc := range docs {
		if doc[fieldKind] != "Deployment" {
			continue
		}

		count++

		spec, err := mapping(doc, "spec")
		if err != nil {
			return err
		}

		template, err := mapping(spec, "template")
		if err != nil {
			return err
		}

		pod, err := mapping(template, "spec")
		if err != nil {
			return err
		}

		if err := patchProviderManager(image, address, serverName, pod); err != nil {
			return err
		}
	}

	if count != 1 {
		return errors.New("expected one manager deployment")
	}

	return nil
}

func patchProviderManager(image, address, serverName string, pod map[string]any) error {
	containers, err := list(pod, "containers")
	if err != nil {
		return err
	}

	var manager map[string]any

	for _, v := range containers {
		c, ok := v.(map[string]any)
		if !ok {
			return errors.New("invalid container")
		}

		if c[nameKey] == "manager" {
			if manager != nil {
				return errors.New("duplicate manager")
			}

			manager = c
		}
	}

	if manager == nil {
		return errors.New("manager container missing")
	}

	manager["image"] = image

	args, err := list(manager, "args")
	if err != nil {
		return err
	}

	replacements := map[string]string{
		"--agent-address=":         "--agent-address=" + address + ":9444",
		"--agent-server-name=":     "--agent-server-name=" + serverName,
		"--agent-ca=":              "--agent-ca=/tls/agent-ca/ca.crt",
		"--agent-client-cert-dir=": "--agent-client-cert-dir=/tls/agent-client",
	}
	if err := patchManagerArguments(args, replacements); err != nil {
		return err
	}

	manager["args"] = args
	manager["securityContext"] = map[string]any{
		"runAsNonRoot":             true,
		"allowPrivilegeEscalation": false,
		"readOnlyRootFilesystem":   true,
		"capabilities":             map[string]any{"drop": []any{"ALL"}},
		"seccompProfile":           map[string]any{typeKey: "RuntimeDefault"},
	}
	pod["securityContext"] = map[string]any{"seccompProfile": map[string]any{typeKey: "RuntimeDefault"}}

	pod["hostAliases"] = []any{map[string]any{"ip": address, "hostnames": []any{serverName}}}
	if err := patchAgentMounts(pod, manager); err != nil {
		return err
	}

	return nil
}

func patchAgentMounts(pod, manager map[string]any) error {
	volumes, err := list(pod, "volumes")
	if err != nil {
		return err
	}

	if err := patchAgentVolumes(volumes); err != nil {
		return err
	}

	volumes, err = replaceNamed(
		volumes,
		nameKey,
		"manager-ssh-public-key",
		map[string]any{nameKey: "manager-ssh-public-key", "secret": map[string]any{fieldSecretName: managerSSHKeyName}},
	)
	if err != nil {
		return err
	}

	pod["volumes"] = volumes

	mounts, err := list(manager, "volumeMounts")
	if err != nil {
		return err
	}

	if err := patchProviderMounts(mounts); err != nil {
		return err
	}

	mounts, err = replaceNamed(
		mounts,
		nameKey,
		"manager-ssh-public-key",
		map[string]any{nameKey: "manager-ssh-public-key", "mountPath": "/etc/k8labs/ssh", "readOnly": true},
	)
	if err != nil {
		return err
	}

	manager["volumeMounts"] = mounts
	env := []any{}

	if existing, found := manager["env"]; found {
		var ok bool

		env, ok = existing.([]any)
		if !ok {
			return errors.New("invalid manager environment")
		}
	}

	env, err = replaceNamed(
		env,
		nameKey,
		"HYPERVISOR_SSH_PUBLIC_KEY_FILE",
		map[string]any{nameKey: "HYPERVISOR_SSH_PUBLIC_KEY_FILE", valueKey: "/etc/k8labs/ssh/ssh-lab.pub"},
	)
	if err != nil {
		return err
	}

	manager["env"] = env

	return nil
}

func patchManagerArguments(args []any, replacements map[string]string) error {
	seen := map[string]bool{}

	for i, v := range args {
		arg, ok := v.(string)
		if !ok {
			return errors.New("invalid manager argument")
		}

		for prefix, value := range replacements {
			if strings.HasPrefix(arg, prefix) {
				if seen[prefix] {
					return errors.New("duplicate agent flag")
				}

				seen[prefix] = true
				args[i] = value
			}
		}
	}

	if len(seen) != len(replacements) {
		return errors.New("manager is missing agent TLS flags")
	}

	return nil
}

func patchAgentVolumes(volumes []any) error {
	volumeSeen := map[string]bool{}

	for _, v := range volumes {
		vol, ok := v.(map[string]any)
		if !ok {
			return errors.New("invalid volume")
		}

		name, _ := vol[nameKey].(string)
		switch name {
		case "agent-client-certs":
			if volumeSeen[name] {
				return errors.New("duplicate agent client volume")
			}

			volumeSeen[name] = true
			vol["secret"] = map[string]any{fieldSecretName: managerAgentClientName}
		case "agent-ca":
			if volumeSeen[name] {
				return errors.New("duplicate agent CA volume")
			}

			volumeSeen[name] = true
			vol["secret"] = map[string]any{
				fieldSecretName: hostAgentCAName,
				"items":         []any{map[string]any{"key": caCrtFile, pathKey: caCrtFile}},
			}
		}
	}

	if len(volumeSeen) != 2 {
		return errors.New("agent TLS volumes missing")
	}

	return nil
}

func patchProviderMounts(mounts []any) error {
	mountSeen := map[string]bool{}

	for _, raw := range mounts {
		mount, ok := raw.(map[string]any)
		if !ok {
			return errors.New("invalid manager mount")
		}

		name, _ := mount[nameKey].(string)

		expected := ""
		if name == "agent-client-certs" {
			expected = "/tls/agent-client"
		}

		if name == "agent-ca" {
			expected = "/tls/agent-ca"
		}

		if expected != "" {
			if mountSeen[name] || mount["mountPath"] != expected || mount["readOnly"] != true {
				return errors.New("invalid agent TLS mount")
			}

			mountSeen[name] = true
		}
	}

	if len(mountSeen) != 2 {
		return errors.New("agent TLS mounts missing")
	}

	return nil
}
