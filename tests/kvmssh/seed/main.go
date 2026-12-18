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
func read(p string) string { b, e := os.ReadFile(p); must(e); return string(b) }
func compressed(p string) string {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	_, e := w.Write([]byte(read(p)))
	must(e)
	must(w.Close())
	return base64.StdEncoding.EncodeToString(b.Bytes())
}
func main() {
	if len(os.Args) != 2 || !filepath.IsAbs(os.Args[1]) {
		fmt.Fprintln(os.Stderr, "expected private directory")
		os.Exit(2)
	}
	d := os.Args[1]
	pub := strings.TrimSpace(read(filepath.Join(d, "client.pub")))
	hostPub := strings.TrimSpace(read(filepath.Join(d, "host.pub")))
	hostPrivate := read(filepath.Join(d, "host"))
	digest := strings.TrimSpace(read(filepath.Join(d, "digest")))
	files := []map[string]any{
		{pathField: "/usr/local/bin/k8labs-guest", permissionsLabel: "0755", "encoding": "gz+b64", fieldContent: compressed(filepath.Join(d, "helper"))},
		{pathField: "/usr/local/libexec/k8labs/cpu_burn", permissionsLabel: "0755", "encoding": "gz+b64", fieldContent: compressed(filepath.Join(d, "cpu_burn"))},
		{pathField: "/etc/k8labs/guest.json", permissionsLabel: "0600", fieldContent: fmt.Sprintf(`{"state_root":"/var/lib/k8labs/guest","cpu_binary":"/usr/local/libexec/k8labs/cpu_burn","cpu_sha256":%q}`, digest)},
		{pathField: "/root/.ssh/authorized_keys", permissionsLabel: "0600", fieldContent: pub + "\n"},
		{pathField: "/etc/ssh/sshd_config.d/01-k8labs-test.conf", permissionsLabel: "0600", fieldContent: "PermitRootLogin prohibit-password\nPasswordAuthentication no\n"},
	}
	config := map[string]any{"disable_root": false, "ssh_pwauth": false, "ssh_deletekeys": true, "ssh_keys": map[string]string{"ed25519_private": hostPrivate, "ed25519_public": hostPub}, "write_files": files, "runcmd": [][]string{{"mkdir", "-p", "-m", "0700", "/var/lib/k8labs/guest"}, {"sh", "-c", "restorecon -RF /root/.ssh /etc/ssh /usr/local/bin/k8labs-guest /usr/local/libexec/k8labs /etc/k8labs /var/lib/k8labs || true"}, {"systemctl", "restart", "sshd"}, {"sh", "-c", "printf 'KVMSSH_BOOT %s\\n' \"$(cat /proc/sys/kernel/random/boot_id)\" > /dev/ttyS0"}}}
	b, e := yaml.Marshal(config)
	must(e)
	must(os.WriteFile(filepath.Join(d, "user-data"), append([]byte("#cloud-config\n"), b...), 0600))
	must(os.WriteFile(filepath.Join(d, "meta-data"), []byte("instance-id: k8labs-disposable-ssh-v1\nlocal-hostname: k8labs-kvmssh\n"), 0600))
	must(os.WriteFile(filepath.Join(d, "known_hosts"), []byte("127.0.0.1 "+hostPub+"\n"), 0600))
}
