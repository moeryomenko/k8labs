//go:build linux

package hostagent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/agent"
	"github.com/moeryomenko/k8labs/internal/qcow"
)

type fakeFence struct {
	calls int
	err   error
}

func (f *fakeFence) Check(context.Context) error { f.calls++; return f.err }
func artifact(t *testing.T, dir, name string, data []byte) (artifactPath, digest string) {
	t.Helper()

	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}

	sum := sha256.Sum256(data)

	return p, fmt.Sprintf("%x", sum)
}

func TestCopyApprovedPreservesHolesAndContents(t *testing.T) {
	dir := t.TempDir()
	data := make([]byte, 4<<20)
	copy(data, "first extent")
	copy(data[2<<20:], "second extent")

	source, digest := artifact(t, dir, "approved", data)

	dest := filepath.Join(dir, "staged")
	if err := copyApproved(t.Context(), source, dest, digest); err != nil {
		t.Fatal(err)
	}

	got, err := os.ReadFile(dest)
	if err != nil || !bytes.Equal(data, got) {
		t.Fatalf("staged artifact differs from approved bytes: %v", err)
	}

	info, err := os.Stat(dest)
	if err != nil {
		t.Fatal(err)
	}

	if blocks := info.Sys().(*syscall.Stat_t).Blocks; blocks*512 >= info.Size()/2 {
		t.Fatalf("zero extents allocated unnecessary blocks: %d", blocks)
	}
}

func TestStageApprovedArtifactsAndVerify(t *testing.T) {
	dir := t.TempDir()

	root := filepath.Join(dir, "host")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer

	raw := bytes.Repeat([]byte("r"), 512)
	if err := qcow.Encode(context.Background(), bytes.NewReader(raw), int64(len(raw)), &buf); err != nil {
		t.Fatal(err)
	}

	image, digest := artifact(t, dir, "image.qcow2", buf.Bytes())
	custom, customDigest := artifact(t, dir, "custom.qcow2", buf.Bytes())
	fw, fwHash := artifact(t, dir, "firmware", []byte("firmware"))
	fence := &fakeFence{}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	images := []Image{
		{Name: k8labsBaseQcow2File, Source: image, SHA256: digest},
		{Name: "k8labs-custom-kernel.qcow2", Source: custom, SHA256: customDigest},
	}

	paths, err := Stage(ctx, root, Input{Images: images, FirmwareSource: fw, FirmwareSHA256: fwHash}, fence)
	if err != nil {
		t.Fatal(err)
	}

	if fence.calls != 2 {
		t.Fatalf("fence calls %d", fence.calls)
	}

	if err = agent.VerifyStaged(ctx, paths.State); err != nil {
		t.Fatal(err)
	}

	manifest, err := os.ReadFile(paths.Manifest)
	if err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{k8labsBaseQcow2File, "k8labs-custom-kernel.qcow2"} {
		if !strings.Contains(string(manifest), "/host-state/images/"+name) {
			t.Fatalf("missing staged image %s", name)
		}
	}

	if err := os.WriteFile(filepath.Join(paths.Images, k8labsBaseQcow2File), []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err = agent.VerifyStaged(ctx, paths.State); err == nil {
		t.Fatal("tampered image accepted")
	}

	if _, err = Stage(ctx, root, Input{Images: []Image{{Name: k8labsBaseQcow2File, Source: image, SHA256: digest}}, FirmwareSource: fw, FirmwareSHA256: fwHash}, fence); err == nil {
		t.Fatal("overwrote state")
	}
}

func TestRejectsUnapprovedAndUnfencedArtifacts(t *testing.T) {
	dir := t.TempDir()

	root := filepath.Join(dir, "host")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}

	img, digest := artifact(t, dir, "image", []byte("not qcow"))
	fw, fwHash := artifact(t, dir, "firmware", []byte("firmware"))
	in := Input{
		Images:         []Image{{Name: "base.qcow2", Source: img, SHA256: digest}},
		FirmwareSource: fw,
		FirmwareSHA256: fwHash,
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if _, err := Stage(ctx, root, in, nil); err == nil {
		t.Fatal("accepted missing fence")
	}

	if _, err := Stage(ctx, root, in, &fakeFence{}); err == nil {
		t.Fatal("accepted invalid qcow")
	}

	in.Images[0].SHA256 = strings.Repeat("0", 64)
	if _, err := Stage(ctx, root, in, &fakeFence{}); err == nil {
		t.Fatal("accepted wrong hash")
	}

	if _, err := os.Stat(filepath.Join(root, "state")); !os.IsNotExist(err) {
		t.Fatal("published failed state")
	}
}
