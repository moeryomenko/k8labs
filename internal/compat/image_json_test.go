package compat

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func TestImageJSONAndNonregularPaths(t *testing.T) {
	rootPath, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	config, err := os.ReadFile(filepath.Join(rootPath, "k8labs.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	imageDir := filepath.Join(dir, "images")
	if err = os.Mkdir(imageDir, 0700); err != nil {
		t.Fatal(err)
	}
	configText := strings.Replace(string(config), "build/k8labs-base.qcow2", filepath.Join(imageDir, "base.qcow2"), 1)
	configText = strings.Replace(configText, "build/CLOUDHV.fd", filepath.Join(imageDir, "firmware.fd"), 1)
	configPath := filepath.Join(dir, "config.yaml")
	if err = os.WriteFile(configPath, []byte(configText), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) ([]byte, error) {
		var out bytes.Buffer
		root := &cobra.Command{Use: "k8labs", SilenceErrors: true, SilenceUsage: true}
		root.SetOut(&out)
		root.SetErr(&out)
		Register(root)
		root.SetArgs(append([]string{"--quiet", "--config", configPath}, args...))
		err := root.Execute()
		return out.Bytes(), err
	}
	for _, args := range [][]string{{"--json", "image", "list"}, {"image", "list", "--output", "json"}, {"--json", "image", "status"}, {"image", "status", "--output", "json"}} {
		b, e := run(args...)
		if e != nil || !json.Valid(b) {
			t.Fatalf("%v: %s %v", args, b, e)
		}
	}
	for _, command := range []string{"list", "status"} {
		for _, format := range []string{"table json", " json", "json ", " ", "bogus"} {
			if _, err := run("image", command, "--output", format); err == nil {
				t.Fatalf("accepted output %q for %s", format, command)
			}
		}
	}
	base := filepath.Join(imageDir, "base.qcow2")
	if err = os.WriteFile(base, []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	statusBytes, statusErr := run("image", "status", "--output", "json")
	if statusErr != nil {
		t.Fatal(statusErr)
	}
	var status struct {
		BaseImage imageFile `json:"base_image"`
		Firmware  imageFile `json:"firmware"`
		BakeImage string    `json:"bake_image"`
	}
	if err := json.Unmarshal(statusBytes, &status); err != nil || !status.BaseImage.Present || status.BaseImage.SizeBytes == nil || *status.BaseImage.SizeBytes != 3 || status.Firmware.Present || status.Firmware.SizeBytes != nil || status.BakeImage == "" {
		t.Fatalf("status=%s err=%v", statusBytes, err)
	}
	b, e := run("image", "list", "--output", "json")
	if e != nil {
		t.Fatal(e)
	}
	var list struct {
		Images []imageFile `json:"images"`
	}
	if err = json.Unmarshal(b, &list); err != nil || len(list.Images) != 1 || *list.Images[0].SizeBytes != 3 {
		t.Fatalf("%s %v", b, err)
	}
	b, e = run("image", "list")
	if e != nil || string(b) != base+" (3 bytes)\n" {
		t.Fatalf("%q %v", b, e)
	}
	if err = os.Remove(base); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(base, 0700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"image", "list"}, {"image", "status"}} {
		if b, e = run(args...); e == nil || len(b) != 0 {
			t.Fatalf("nonregular accepted: %v %q %v", args, b, e)
		}
	}
	if err = os.Remove(base); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(dir, base); err != nil {
		t.Fatal(err)
	}
	if _, e = run("image", "status"); e == nil {
		t.Fatal("symlink accepted")
	}
}
