//go:build linux

// seed generates only the disposable cloud-init input in a private directory.
package main

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v3"
)

func must(e error) {
	if e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}

func read(root *os.Root, name string) string { b, e := root.ReadFile(name); must(e); return string(b) }

func compressed(root *os.Root, name string) string {
	var b bytes.Buffer

	w := gzip.NewWriter(&b)
	_, e := w.Write([]byte(read(root, name)))
	must(e)
	must(w.Close())

	return base64.StdEncoding.EncodeToString(b.Bytes())
}

func main() {
	if len(os.Args) != 2 || !filepath.IsAbs(os.Args[1]) {
		fmt.Fprintln(os.Stderr, "expected private directory")
		os.Exit(2)
	}

	root, e := os.OpenRoot(os.Args[1])
	must(e)

	defer func() { _ = root.Close() }()

	pub := strings.TrimSpace(read(root, "client.pub"))
	hostPub := strings.TrimSpace(read(root, "host.pub"))
	hostPrivate := read(root, "host")
	digest := strings.TrimSpace(read(root, "digest"))
	files := []map[string]any{
		{
			pathField:        "/usr/local/bin/k8labs-guest",
			permissionsLabel: "0755",
			"encoding":       "gz+b64",
			fieldContent:     compressed(root, "helper"),
		},
		{
			pathField:        "/usr/local/libexec/k8labs/cpu_burn",
			permissionsLabel: "0755",
			"encoding":       "gz+b64",
			fieldContent:     compressed(root, "cpu_burn"),
		},
		{
			pathField:        "/etc/k8labs/guest.json",
			permissionsLabel: "0600",
			fieldContent: fmt.Sprintf(
				`{"state_root":"/var/lib/k8labs/guest","cpu_binary":"/usr/local/libexec/k8labs/cpu_burn","cpu_sha256":%q}`,
				digest,
			),
		},
		{pathField: "/root/.ssh/authorized_keys", permissionsLabel: "0600", fieldContent: pub + "\n"},
		{
			pathField:        "/etc/ssh/sshd_config.d/01-k8labs-test.conf",
			permissionsLabel: "0600",
			fieldContent:     "PermitRootLogin prohibit-password\nPasswordAuthentication no\n",
		},
	}
	config := map[string]any{
		"disable_root":   false,
		"ssh_pwauth":     false,
		"ssh_deletekeys": true,
		"ssh_keys":       map[string]string{"ed25519_private": hostPrivate, "ed25519_public": hostPub},
		"write_files":    files,
		"runcmd": [][]string{
			{"mkdir", "-p", "-m", "0700", "/var/lib/k8labs/guest"},
			{
				"sh",
				"-c",
				"restorecon -RF /root/.ssh /etc/ssh /usr/local/bin/k8labs-guest /usr/local/libexec/k8labs /etc/k8labs /var/lib/k8labs || true",
			},
			{"systemctl", "restart", "sshd"},
			{"sh", "-c", "printf 'KVMSSH_BOOT %s\\n' \"$(cat /proc/sys/kernel/random/boot_id)\" > /dev/ttyS0"},
		},
	}
	b, e := yaml.Marshal(config)
	must(e)
	must(root.WriteFile("user-data", append([]byte("#cloud-config\n"), b...), 0o600))
	must(
		root.WriteFile("meta-data", []byte("instance-id: k8labs-disposable-ssh-v1\nlocal-hostname: k8labs-kvmssh\n"), 0o600),
	)
	must(root.WriteFile("known_hosts", []byte("127.0.0.1 "+hostPub+"\n"), 0o600))
}
