package agent

import (
	"cmp"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strings"
)

// DefaultSocketRoot is the socket location inside the HostAgent container and
// the default source directory on the host.
const DefaultSocketRoot = "/tmp/ch-capi"

// QuadletInputs names explicit, host-owned paths; rendering performs no writes.
type QuadletInputs struct {
	Image, Address, Root, RuntimeDir, UnitDir, CloudHypervisor string
	SocketRoot, VMUnitDir                                      string
}

func safeValue(s string) bool { return s != "" && !strings.ContainsAny(s, " \t\r\n\x00:%\\\"") }
func safePath(s string) bool  { return filepath.IsAbs(s) && filepath.Clean(s) == s && safeValue(s) }

// RenderQuadlet preserves the historical unit layout for isolated preview.
// Publication and systemd reload require separately verified ownership.
func RenderQuadlet(in QuadletInputs) (string, error) {
	at := strings.LastIndex(in.Image, "@sha256:")
	if at < 1 || strings.ContainsAny(in.Image, " \t\r\n\x00%\\\"") {
		return "", errors.New("invalid image reference")
	}

	digest := in.Image[at+8:]

	b, err := hex.DecodeString(digest)
	if err != nil || len(b) != 32 || hex.EncodeToString(b) != digest {
		return "", errors.New("image must be digest pinned")
	}

	if net.ParseIP(in.Address) == nil {
		return "", errors.New("invalid agent address")
	}

	in.SocketRoot = cmp.Or(in.SocketRoot, DefaultSocketRoot)
	vmUnits := cmp.Or(in.VMUnitDir, in.UnitDir)

	if in.SocketRoot == "/" {
		return "", errors.New("invalid HostAgent socket root")
	}

	for _, p := range []string{in.Root, in.RuntimeDir, in.UnitDir, vmUnits, in.CloudHypervisor, in.SocketRoot} {
		if !safePath(p) {
			return "", errors.New("invalid quadlet path")
		}
	}

	tls := filepath.Join(in.Root, "tls")
	state := filepath.Join(in.Root, "state")
	images := filepath.Join(state, "images")
	firmware := filepath.Join(state, "firmware")
	vms := filepath.Join(state, "vms")
	manifest := filepath.Join(state, "manifest.json")
	dbus := filepath.Join(in.RuntimeDir, "bus")
	network := filepath.Join(in.RuntimeDir, "k8snet")
	socket := filepath.Join(network, "control.sock")

	return fmt.Sprintf(`[Unit]
Description=k8labs Hypervisor HostAgent
After=network-online.target
Wants=network-online.target

[Container]
Image=%s
Pull=never
Network=kind
IP=%s
Entrypoint=/usr/local/bin/hypervisor-agent
User=0
Volume=%s/server.crt:/tls/server/tls.crt:ro
Volume=%s/server.key:/tls/server/tls.key:ro
Volume=%s/ca.crt:/tls/ca/ca.crt:ro
Volume=%s:/state:rw
Volume=%s:/state/images:ro
Volume=%s:/state/firmware:ro
Volume=%s:/state/manifest.json:ro
Volume=/dev/kvm:/dev/kvm:rw
Volume=%s:%s:rw
Volume=%s:%s:rw
Volume=%s:%s:rw
Volume=%s:%s:ro
Volume=%s:%s:rw
Volume=%s:%s:rw
ReadOnly=true
NoNewPrivileges=true
DropCapability=all
SecurityLabelDisable=false
Exec=--listen=0.0.0.0:9444 --node-id=k8labs-host --tls-cert-dir=/tls/server --client-ca=/tls/ca/ca.crt --inventory=/state/inventory.db --user-dbus-address=unix:path=%s --kvm=/dev/kvm --k8netd-socket=%s --artifact-root=%s --base-image-root=%s --firmware-root=%s --artifact-manifest=%s --unit-dir=%s --cloud-hypervisor=%s

[Service]
Restart=always
RestartSec=3

[Install]
WantedBy=default.target
`, in.Image, in.Address, tls, tls, tls, state, images, firmware, manifest, dbus, dbus, network, network,
		in.SocketRoot, DefaultSocketRoot, state, state, vms, vms, vmUnits, vmUnits, dbus, socket,
		vms, images, firmware, manifest, vmUnits, in.CloudHypervisor), nil
}
