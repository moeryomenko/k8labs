package hostagent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/moeryomenko/k8labs/internal/agent"
)

const (
	// DefaultSocketRoot is the host directory where the HostAgent API sockets
	// live. Settings files written before the key existed fall back to it.
	DefaultSocketRoot    = agent.DefaultSocketRoot
	settingsFileName     = "settings.json"
	invalidSettingsError = "invalid HostAgent settings"

	settingsKeyAgentAddress      = "agent_address"
	settingsKeyManagerIdentity   = "manager_identity"
	settingsKeyReleaseProxyImage = "release_proxy_image"
	settingsKeyServerName        = "server_name"
	settingsKeySocketRoot        = "socket_root"
	settingsKeySSHPublicKey      = "ssh_public_key"
	settingsKeyTLSDir            = "tls_dir"
	settingsKeyUnit              = "unit"
)

// AgentSettings is the document at <root>/settings.json. The six required
// keys identify the installed HostAgent; ReleaseProxyImage and SocketRoot are
// optional keys retained for compatibility with older installations.
type AgentSettings struct {
	AgentAddress      string `json:"agent_address"`
	ServerName        string `json:"server_name"`
	ManagerIdentity   string `json:"manager_identity"`
	Unit              string `json:"unit"`
	TLSDir            string `json:"tls_dir"`
	SSHPublicKey      string `json:"ssh_public_key"`
	ReleaseProxyImage string `json:"release_proxy_image"`
	SocketRoot        string `json:"socket_root"`
}

// Render returns the deterministic settings document. Object keys are sorted
// and the document ends with a newline, matching the legacy toolchain bytes.
func (s AgentSettings) Render() string {
	fields := map[string]string{
		settingsKeyAgentAddress:      s.AgentAddress,
		settingsKeyManagerIdentity:   s.ManagerIdentity,
		settingsKeyReleaseProxyImage: s.ReleaseProxyImage,
		settingsKeyServerName:        s.ServerName,
		settingsKeySocketRoot:        s.SocketRoot,
		settingsKeySSHPublicKey:      s.SSHPublicKey,
		settingsKeyTLSDir:            s.TLSDir,
		settingsKeyUnit:              s.Unit,
	}

	var buffer bytes.Buffer

	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)

	if err := encoder.Encode(fields); err != nil {
		return ""
	}

	return buffer.String()
}

// ParseAgentSettings parses a settings.json document. Required keys must be
// present. Non-string values keep legacy JSON-text semantics, while missing
// optional keys use their documented defaults.
func ParseAgentSettings(raw []byte) (AgentSettings, error) {
	var value any

	var message json.RawMessage
	if err := json.Unmarshal(raw, &message); err != nil {
		return AgentSettings{}, fmt.Errorf("%s: %w", invalidSettingsError, err)
	}

	decoder := json.NewDecoder(bytes.NewReader(message))
	decoder.UseNumber()

	if err := decoder.Decode(&value); err != nil {
		return AgentSettings{}, fmt.Errorf("%s: %w", invalidSettingsError, err)
	}

	object, ok := value.(map[string]any)
	if !ok {
		return AgentSettings{}, errors.New(invalidSettingsError)
	}

	return agentSettingsFromObject(object)
}

func agentSettingsFromObject(object map[string]any) (AgentSettings, error) {
	required := []string{
		settingsKeyAgentAddress,
		settingsKeyServerName,
		settingsKeyManagerIdentity,
		settingsKeyUnit,
		settingsKeyTLSDir,
		settingsKeySSHPublicKey,
	}
	values := make(map[string]string, len(required))

	for _, name := range required {
		value, err := requiredSettingsField(object, name)
		if err != nil {
			return AgentSettings{}, err
		}

		values[name] = value
	}

	releaseProxyImage, err := optionalSettingsField(object, settingsKeyReleaseProxyImage)
	if err != nil {
		return AgentSettings{}, err
	}

	return AgentSettings{
		AgentAddress:      values[settingsKeyAgentAddress],
		ServerName:        values[settingsKeyServerName],
		ManagerIdentity:   values[settingsKeyManagerIdentity],
		Unit:              values[settingsKeyUnit],
		TLSDir:            values[settingsKeyTLSDir],
		SSHPublicKey:      values[settingsKeySSHPublicKey],
		ReleaseProxyImage: releaseProxyImage,
		SocketRoot:        settingsSocketRoot(object),
	}, nil
}

func requiredSettingsField(object map[string]any, name string) (string, error) {
	value, ok := object[name]
	if !ok {
		return "", fmt.Errorf("%s: missing %s; reinstall the agent", invalidSettingsError, name)
	}

	return settingsFieldText(value)
}

func optionalSettingsField(object map[string]any, name string) (string, error) {
	value, ok := object[name]
	if !ok {
		return "", nil
	}

	return settingsFieldText(value)
}

func settingsFieldText(value any) (string, error) {
	if text, ok := value.(string); ok {
		return text, nil
	}

	var buffer bytes.Buffer

	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)

	if err := encoder.Encode(value); err != nil {
		return "", fmt.Errorf("%s: %w", invalidSettingsError, err)
	}

	return strings.TrimSuffix(buffer.String(), "\n"), nil
}

func settingsSocketRoot(object map[string]any) string {
	socketRoot, ok := object[settingsKeySocketRoot].(string)
	if !ok {
		return DefaultSocketRoot
	}

	return socketRoot
}

// ReadAgentSettings reads <root>/settings.json. An absent file reports the
// installation hint; malformed content is reported by ParseAgentSettings.
func ReadAgentSettings(root string) (AgentSettings, error) {
	path := filepath.Join(root, settingsFileName)

	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return AgentSettings{}, fmt.Errorf(
				"HostAgent settings are missing: %s; run `k8labs agent install` first",
				path,
			)
		}

		return AgentSettings{}, fmt.Errorf("read HostAgent settings %s: %w", path, err)
	}

	return ParseAgentSettings(raw)
}
