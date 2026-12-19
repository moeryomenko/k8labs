package hostagent

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	settingsTestAddress = "10.89.0.2"
	settingsTestSuffix  = "; reinstall the agent"
)

func legacySettings() AgentSettings {
	return AgentSettings{
		AgentAddress:      settingsTestAddress,
		ServerName:        "hypervisor-agent",
		ManagerIdentity:   "spiffe://k8labs/provider/manager",
		Unit:              "/home/u/.config/containers/systemd/k8labs-hypervisor-agent.container",
		TLSDir:            "/home/u/.config/k8labs/host-agent/tls",
		SSHPublicKey:      "/home/u/.config/k8labs/host-agent/ssh/id_ed25519.pub",
		ReleaseProxyImage: "",
		SocketRoot:        DefaultSocketRoot,
	}
}

func requiredSettingsMap() map[string]any {
	return map[string]any{
		settingsKeyAgentAddress:    settingsTestAddress,
		settingsKeyServerName:      "hypervisor-agent",
		settingsKeyManagerIdentity: "spiffe://k8labs/provider/manager",
		settingsKeyUnit:            "/unit",
		settingsKeyTLSDir:          "/tls",
		settingsKeySSHPublicKey:    "/key.pub",
	}
}

func marshalTestSettings(t *testing.T, fields map[string]any) []byte {
	t.Helper()

	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}

	return raw
}

func TestAgentSettingsRenderMatchesLegacyDocument(t *testing.T) {
	settings := legacySettings()
	want := `{"agent_address":"10.89.0.2","manager_identity":"spiffe://k8labs/provider/manager","release_proxy_image":"","server_name":"hypervisor-agent","socket_root":"/tmp/ch-capi","ssh_public_key":"/home/u/.config/k8labs/host-agent/ssh/id_ed25519.pub","tls_dir":"/home/u/.config/k8labs/host-agent/tls","unit":"/home/u/.config/containers/systemd/k8labs-hypervisor-agent.container"}` + "\n"

	if got := settings.Render(); got != want {
		t.Fatalf("Render() = %q, want %q", got, want)
	}

	parsed, err := ParseAgentSettings([]byte(want))
	if err != nil {
		t.Fatal(err)
	}

	if parsed != settings {
		t.Fatalf("round trip = %#v, want %#v", parsed, settings)
	}
}

func TestParseAgentSettingsDefaultsAndLegacyValues(t *testing.T) {
	t.Run("optional keys default", func(t *testing.T) {
		parsed, err := ParseAgentSettings(marshalTestSettings(t, requiredSettingsMap()))
		if err != nil {
			t.Fatal(err)
		}

		if parsed.ReleaseProxyImage != "" || parsed.SocketRoot != DefaultSocketRoot {
			t.Fatalf("defaults = %#v", parsed)
		}
	})

	t.Run("non-string required values stringify", func(t *testing.T) {
		fields := map[string]any{
			settingsKeyAgentAddress:    42,
			settingsKeyServerName:      true,
			settingsKeyManagerIdentity: nil,
			settingsKeyUnit:            "/unit",
			settingsKeyTLSDir:          map[string]any{"b": "x", "a": 1},
			settingsKeySSHPublicKey:    []any{"/key.pub", 1},
		}

		parsed, err := ParseAgentSettings(marshalTestSettings(t, fields))
		if err != nil {
			t.Fatal(err)
		}

		if parsed.AgentAddress != "42" || parsed.ServerName != "true" || parsed.ManagerIdentity != "null" ||
			parsed.TLSDir != `{"a":1,"b":"x"}` || parsed.SSHPublicKey != `["/key.pub",1]` {
			t.Fatalf("stringified = %#v", parsed)
		}
	})

	t.Run("release proxy non-string stringifies", func(t *testing.T) {
		fields := requiredSettingsMap()
		fields[settingsKeyReleaseProxyImage] = []any{"proxy", 1}

		parsed, err := ParseAgentSettings(marshalTestSettings(t, fields))
		if err != nil {
			t.Fatal(err)
		}

		if parsed.ReleaseProxyImage != `["proxy",1]` {
			t.Fatalf("release_proxy_image = %q", parsed.ReleaseProxyImage)
		}
	})

	t.Run("socket root string preserved", func(t *testing.T) {
		fields := requiredSettingsMap()
		fields[settingsKeySocketRoot] = "/custom/root"

		parsed, err := ParseAgentSettings(marshalTestSettings(t, fields))
		if err != nil {
			t.Fatal(err)
		}

		if parsed.SocketRoot != "/custom/root" {
			t.Fatalf("socket_root = %q", parsed.SocketRoot)
		}
	})

	t.Run("empty socket root preserved", func(t *testing.T) {
		fields := requiredSettingsMap()
		fields[settingsKeySocketRoot] = ""

		parsed, err := ParseAgentSettings(marshalTestSettings(t, fields))
		if err != nil {
			t.Fatal(err)
		}

		if parsed.SocketRoot != "" {
			t.Fatalf("socket_root = %q", parsed.SocketRoot)
		}
	})

	t.Run("non-string socket root defaults", func(t *testing.T) {
		rootPath := "/root"

		for _, value := range []any{nil, 42, true, []any{rootPath}, map[string]any{"path": rootPath}} {
			fields := requiredSettingsMap()
			fields[settingsKeySocketRoot] = value

			parsed, err := ParseAgentSettings(marshalTestSettings(t, fields))
			if err != nil {
				t.Fatal(err)
			}

			if parsed.SocketRoot != DefaultSocketRoot {
				t.Fatalf("socket_root for %#v = %q", value, parsed.SocketRoot)
			}
		}
	})
}

func TestParseAgentSettingsRejectsMissingAndMalformedDocuments(t *testing.T) {
	t.Run("each required field reports legacy wording", func(t *testing.T) {
		names := []string{
			settingsKeyAgentAddress,
			settingsKeyServerName,
			settingsKeyManagerIdentity,
			settingsKeyUnit,
			settingsKeyTLSDir,
			settingsKeySSHPublicKey,
		}
		for _, name := range names {
			fields := requiredSettingsMap()
			delete(fields, name)

			_, err := ParseAgentSettings(marshalTestSettings(t, fields))
			want := fmt.Sprintf("%s: missing %s%s", invalidSettingsError, name, settingsTestSuffix)

			if err == nil || err.Error() != want {
				t.Fatalf("missing %s error = %v, want %q", name, err, want)
			}
		}
	})

	t.Run("incomplete legacy example names missing field", func(t *testing.T) {
		_, err := ParseAgentSettings([]byte(`{"agent_address":"10.89.0.2"}`))
		want := "invalid HostAgent settings: missing server_name; reinstall the agent"

		if err == nil || err.Error() != want {
			t.Fatalf("error = %v, want %q", err, want)
		}
	})

	t.Run("non-object rejected", func(t *testing.T) {
		for _, raw := range []string{`[1,2]`, `"text"`, `null`, `42`, `true`} {
			_, err := ParseAgentSettings([]byte(raw))
			if err == nil || err.Error() != invalidSettingsError {
				t.Fatalf("raw %s error = %v", raw, err)
			}
		}
	})

	t.Run("invalid JSON retains legacy prefix", func(t *testing.T) {
		for _, raw := range []string{`{`, `{}{}`, ``, `{"agent_address":}`} {
			_, err := ParseAgentSettings([]byte(raw))
			if err == nil || !strings.HasPrefix(err.Error(), invalidSettingsError+":") {
				t.Fatalf("raw %q error = %v", raw, err)
			}
		}
	})
}

func TestReadAgentSettingsMissingAndRoundTrip(t *testing.T) {
	directory := t.TempDir()
	missingPath := filepath.Join(directory, settingsFileName)

	_, err := ReadAgentSettings(directory)
	want := "HostAgent settings are missing: " + missingPath + "; run `k8labs agent install` first"

	if err == nil || err.Error() != want {
		t.Fatalf("missing error = %v, want %q", err, want)
	}

	settings := legacySettings()
	path := filepath.Join(directory, settingsFileName)

	if err := os.WriteFile(path, []byte(settings.Render()), 0o600); err != nil {
		t.Fatal(err)
	}

	parsed, err := ReadAgentSettings(directory)
	if err != nil {
		t.Fatal(err)
	}

	if parsed != settings {
		t.Fatalf("read = %#v, want %#v", parsed, settings)
	}

	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err = ReadAgentSettings(directory)
	if err == nil || !strings.HasPrefix(err.Error(), invalidSettingsError+":") {
		t.Fatalf("malformed error = %v", err)
	}
}
