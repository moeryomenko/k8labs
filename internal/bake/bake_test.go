//go:build linux

package bake

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/execx"
)

type testLease struct{}

func (testLease) Check(context.Context) error { return nil }

func qcowFixture() []byte {
	b := make([]byte, 2048)
	copy(b, "QFI\xfb")
	binary.BigEndian.PutUint32(b[4:], 3)
	binary.BigEndian.PutUint32(b[20:], 9)
	binary.BigEndian.PutUint64(b[24:], 4096)
	binary.BigEndian.PutUint32(b[36:], 1)
	binary.BigEndian.PutUint64(b[40:], 512)
	binary.BigEndian.PutUint64(b[48:], 1024)
	binary.BigEndian.PutUint32(b[56:], 1)
	binary.BigEndian.PutUint32(b[96:], 4)
	binary.BigEndian.PutUint32(b[100:], 104)
	binary.BigEndian.PutUint64(b[1024:], 1536)

	for i := 0; i < 4; i++ {
		binary.BigEndian.PutUint16(b[1536+i*2:], 1)
	}

	return b
}

func fixture(t *testing.T) (string, Options) {
	t.Helper()

	root := t.TempDir()
	for name, data := range map[string]string{"versions.lock.yaml": "lock", "build/fedora-cloud-base.qcow2": "base", buildFedoraCloudBaseRawPath: strings.Repeat("r", 512), "build/CLOUDHV.fd": "firmware", "build/cloudinit.img": "cidata", "packer/vars.pkrvars.hcl": "", "packer/base.pkr.hcl": "template", "extensions/a": "ext"} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	sum := sha256.Sum256([]byte("base"))
	digest := func(s string) string { d := sha256.Sum256([]byte(s)); return hex.EncodeToString(d[:]) }
	source := hex.EncodeToString(sum[:])

	vars := "cloud_image_checksum = \"" + source + "\"\ncloud_image_path = \"../build/fedora-cloud-base.raw\"\nfirmware_path = \"../build/CLOUDHV.fd\"\ncloudinit_disk_path = \"../build/cloudinit.img\"\n"
	if err := os.WriteFile(filepath.Join(root, packerName, "vars.pkrvars.hcl"), []byte(vars), 0o600); err != nil {
		t.Fatal(err)
	}

	return root, Options{
		BakeImage:      "localhost/bake:dev",
		ImageID:        "sha256:" + strings.Repeat("a", 64),
		VarFile:        "vars.pkrvars.hcl",
		Only:           "cloud-hypervisor.base",
		SourceSHA256:   source,
		RawSHA256:      digest(strings.Repeat("r", 512)),
		FirmwareSHA256: digest("firmware"),
		CIDATASHA256:   digest("cidata"),
	}
}

func TestIsolatedBakeAndVerifiedWarmReuse(t *testing.T) {
	root, opts := fixture(t)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	plan, err := PlanInputs(ctx, root, opts)
	if err != nil {
		t.Fatal(err)
	}

	again, err := PlanInputs(ctx, root, opts)
	if err != nil || plan.ID != again.ID {
		t.Fatalf("nondeterministic plan %v", err)
	}

	w, err := Stage(ctx, plan, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	calls := 0
	runner := func(ctx context.Context, r execx.Request) (execx.Result, error) {
		calls++

		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("unbounded process")
		}

		if r.Path == podmanPath && r.Args[0] == commandImage {
			return execx.Result{Stdout: []byte(strings.TrimPrefix(opts.ImageID, "sha256:") + "\n")}, nil
		}

		if r.Path == podmanPath && r.Args[0] == "run" {
			sawRaw := false

			for _, arg := range r.Args {
				if arg == "-var=cloud_image_path=../build/working.raw" {
					sawRaw = true
				}
			}

			if !sawRaw {
				t.Fatal("Packer did not receive private raw copy")
			}

			found := false

			for _, arg := range r.Args {
				if arg == opts.ImageID {
					found = true
				}

				if arg == opts.BakeImage {
					t.Fatal("mutable tag used for execution")
				}
			}

			if !found {
				t.Fatal("immutable image ID missing")
			}

			if err := os.WriteFile(filepath.Join(w.Path(), "build", "working.raw"), []byte(strings.Repeat("m", 512)), 0o600); err != nil {
				t.Fatal(err)
			}

			return execx.Result{}, nil
		}

		return execx.Result{}, errors.New("unexpected command")
	}
	o := RunOptions{Podman: podmanPath, Lease: testLease{}}

	result, err := w.Run(ctx, o, runner)
	if err != nil || result.Reused || calls != 2 {
		t.Fatalf("result=%+v calls=%d err=%v", result, calls, err)
	}

	reopened, err := OpenWorkspace(ctx, w.Path(), plan)
	if err != nil {
		t.Fatal(err)
	}

	warm, err := reopened.Run(ctx, RunOptions{Offline: true}, nil)
	if err != nil || !warm.Reused || warm.SHA256 != result.SHA256 {
		t.Fatalf("warm=%+v err=%v", warm, err)
	}

	input, err := os.ReadFile(filepath.Join(w.Path(), "build", "fedora-cloud-base.raw"))
	if err != nil || string(input) != strings.Repeat("r", 512) {
		t.Fatalf("approved raw input changed: %v", err)
	}

	originalOutput, err := os.ReadFile(result.Path)
	if err != nil {
		t.Fatal(err)
	}

	receiptPath := filepath.Join(w.Path(), ".receipt.json")

	originalReceipt, err := os.ReadFile(receiptPath)
	if err != nil {
		t.Fatal(err)
	}

	forged := qcowFixture()
	if err = os.WriteFile(result.Path, forged, 0o600); err != nil {
		t.Fatal(err)
	}

	var rec receipt
	if err = json.Unmarshal(originalReceipt, &rec); err != nil {
		t.Fatal(err)
	}

	digest := sha256.Sum256(forged)
	rec.OutputSHA256 = hex.EncodeToString(digest[:])

	forgedReceipt, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}

	if err = os.WriteFile(receiptPath, forgedReceipt, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err = reopened.Run(ctx, RunOptions{Offline: true}, nil); err == nil {
		t.Fatal("accepted unrelated qcow2 with forged receipt")
	}

	if err = os.WriteFile(result.Path, originalOutput, 0o600); err != nil {
		t.Fatal(err)
	}

	if err = os.WriteFile(receiptPath, originalReceipt, 0o600); err != nil {
		t.Fatal(err)
	}

	target := filepath.Join(w.Path(), "other-image")
	if err = os.WriteFile(target, []byte("baked"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err = os.Remove(result.Path); err != nil {
		t.Fatal(err)
	}

	if err = os.Symlink(target, result.Path); err != nil {
		t.Fatal(err)
	}

	if _, err = reopened.Run(ctx, RunOptions{Offline: true}, nil); err == nil {
		t.Fatal("symlink output accepted")
	}

	if err = os.Remove(result.Path); err != nil {
		t.Fatal(err)
	}

	if err = os.WriteFile(result.Path, []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err = reopened.Run(ctx, RunOptions{Offline: true}, nil); err == nil {
		t.Fatal("modified output accepted")
	}
}

func TestMissingInputsAndInterruptedBake(t *testing.T) {
	root, opts := fixture(t)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	bad := opts

	bad.SourceSHA256 = strings.Repeat("0", 64)
	if _, err := PlanInputs(ctx, root, bad); err == nil {
		t.Fatal("unapproved source image accepted")
	}

	if err := os.Remove(filepath.Join(root, packerName, "vars.pkrvars.hcl")); err != nil {
		t.Fatal(err)
	}

	if _, err := PlanInputs(ctx, root, opts); err == nil {
		t.Fatal("missing vars accepted")
	}

	root, opts = fixture(t)

	p, err := PlanInputs(ctx, root, opts)
	if err != nil {
		t.Fatal(err)
	}

	w, err := Stage(ctx, p, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	run := func(_ context.Context, r execx.Request) (execx.Result, error) {
		if r.Path == podmanPath {
			if r.Args[0] == commandImage {
				return execx.Result{Stdout: []byte(opts.ImageID)}, nil
			}
		}

		return execx.Result{}, errors.New("interrupted")
	}

	o := RunOptions{Podman: podmanPath, Lease: testLease{}}
	if _, err = w.Run(ctx, o, run); err == nil {
		t.Fatal("interrupted bake accepted")
	}

	if _, err = w.Run(ctx, o, run); err == nil {
		t.Fatal("uncertain bake replayed")
	}
}

func TestPrepreparedInputsAndPinnedVariables(t *testing.T) {
	for _, tc := range []struct {
		name  string
		alter func(*testing.T, string, *Options)
	}{
		{"raw digest required", func(_ *testing.T, _ string, o *Options) { o.RawSHA256 = "" }},
		{"firmware digest required", func(_ *testing.T, _ string, o *Options) { o.FirmwareSHA256 = "" }},
		{"cidata digest required", func(_ *testing.T, _ string, o *Options) { o.CIDATASHA256 = "" }},
		{"raw tamper", func(t *testing.T, root string, _ *Options) {
			if err := os.WriteFile(filepath.Join(root, "build", "fedora-cloud-base.raw"), []byte("tamper"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"variables mismatch", func(t *testing.T, root string, _ *Options) {
			if err := os.WriteFile(filepath.Join(root, packerName, "vars.pkrvars.hcl"), []byte("cloud_image_checksum = \"wrong\"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"linked firmware", func(t *testing.T, root string, _ *Options) {
			p := filepath.Join(root, "build", "CLOUDHV.fd")
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}

			if err := os.Symlink(filepath.Join(root, "build", "cloudinit.img"), p); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, o := fixture(t)
			tc.alter(t, root, &o)

			if _, err := PlanInputs(context.Background(), root, o); err == nil {
				t.Fatal("accepted invalid inputs")
			}
		})
	}
}

func TestQCOW2HeaderValidation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func([]byte) []byte
		valid  bool
	}{
		{"standalone", func(b []byte) []byte { return b }, true},
		{"arbitrary bytes", func([]byte) []byte { return []byte("baked") }, false},
		{"bad magic", func(b []byte) []byte { b[0] = 0; return b }, false},
		{"backing offset", func(b []byte) []byte { binary.BigEndian.PutUint64(b[8:], 512); return b }, false},
		{"backing name length", func(b []byte) []byte { binary.BigEndian.PutUint32(b[16:], 1); return b }, false},
		{"bad metadata offset", func(b []byte) []byte { binary.BigEndian.PutUint64(b[40:], 999999); return b }, false},
		{"missing refcount block", func(b []byte) []byte { binary.BigEndian.PutUint64(b[1024:], 0); return b }, false},
		{"unsupported feature", func(b []byte) []byte { binary.BigEndian.PutUint64(b[72:], 1); return b }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), commandImage)
			if err := os.WriteFile(p, tc.change(qcowFixture()), 0o600); err != nil {
				t.Fatal(err)
			}

			_, err := outputHash(context.Background(), p, false)
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v err=%v", tc.valid, err)
			}
		})
	}
}

func TestReceiptAndMarkersRejectUnsafeFiles(t *testing.T) {
	for _, kind := range []string{symlinkLabel, hardLinkName, fifoLabel, "oversized", "bad-json"} {
		t.Run(kind, func(t *testing.T) {
			root, o := fixture(t)

			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()

			plan, err := PlanInputs(ctx, root, o)
			if err != nil {
				t.Fatal(err)
			}

			w, err := Stage(ctx, plan, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}

			receipt := filepath.Join(w.Path(), ".receipt.json")
			target := filepath.Join(w.Path(), "target")

			switch kind {
			case symlinkLabel:
				if err := os.WriteFile(target, []byte("{}"), 0o600); err != nil {
					t.Fatal(err)
				}

				err = os.Symlink(target, receipt)
			case hardLinkName:
				if err := os.WriteFile(target, []byte("{}"), 0o600); err != nil {
					t.Fatal(err)
				}

				err = os.Link(target, receipt)
			case fifoLabel:
				err = syscall.Mkfifo(receipt, 0o600)
			case "oversized":
				err = os.WriteFile(receipt, []byte(strings.Repeat("x", 4097)), 0o600)
			case "bad-json":
				err = os.WriteFile(receipt, []byte(`{"plan":"x","plan":"y"}`), 0o600)
			}

			if err != nil {
				t.Fatal(err)
			}

			if _, err = w.Run(ctx, RunOptions{Offline: true}, nil); err == nil {
				t.Fatal("accepted unsafe receipt")
			}
		})
	}
}

func TestCancelledAndOfflineColdBakeFailClosed(t *testing.T) {
	root, o := fixture(t)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	p, err := PlanInputs(ctx, root, o)
	if err != nil {
		t.Fatal(err)
	}

	w, err := Stage(ctx, p, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	if _, err = w.Run(ctx, RunOptions{Offline: true}, nil); err == nil {
		t.Fatal("cold offline bake accepted")
	}

	cancelled, stop := context.WithCancel(ctx)
	stop()

	if _, err = w.Run(cancelled, RunOptions{Offline: true}, nil); err == nil {
		t.Fatal("cancellation ignored")
	}
}

func TestNoopAndStagedTamperCannotPublish(t *testing.T) {
	for _, kind := range []string{"noop", "staged-tamper"} {
		t.Run(kind, func(t *testing.T) {
			root, o := fixture(t)

			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()

			plan, err := PlanInputs(ctx, root, o)
			if err != nil {
				t.Fatal(err)
			}

			w, err := Stage(ctx, plan, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}

			runner := func(_ context.Context, r execx.Request) (execx.Result, error) {
				if r.Args[0] == commandImage {
					return execx.Result{Stdout: []byte(o.ImageID)}, nil
				}

				if kind == "staged-tamper" {
					if err := os.WriteFile(filepath.Join(w.Path(), "build", "working.raw"), []byte(strings.Repeat("m", 512)), 0o600); err != nil {
						t.Fatal(err)
					}

					if err := os.WriteFile(filepath.Join(w.Path(), "build", "CLOUDHV.fd"), []byte("changed"), 0o600); err != nil {
						t.Fatal(err)
					}
				}

				return execx.Result{}, nil
			}
			if _, err = w.Run(ctx, RunOptions{Podman: podmanPath, Lease: testLease{}}, runner); err == nil {
				t.Fatal("accepted invalid runner output")
			}

			if _, err = os.Lstat(filepath.Join(w.Path(), ".receipt.json")); !os.IsNotExist(err) {
				t.Fatalf("receipt unexpectedly published: %v", err)
			}
		})
	}
}

func TestUnsafeLocksAndLinkedWorkspaceFail(t *testing.T) {
	for _, kind := range []string{fifoLabel, hardLinkName, symlinkLabel} {
		t.Run(kind, func(t *testing.T) {
			root, o := fixture(t)

			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()

			plan, err := PlanInputs(ctx, root, o)
			if err != nil {
				t.Fatal(err)
			}

			w, err := Stage(ctx, plan, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}

			lock := filepath.Join(w.Path(), ".bake.lock")
			target := filepath.Join(w.Path(), "target")

			if kind == fifoLabel {
				err = syscall.Mkfifo(lock, 0o600)
			} else {
				if err = os.WriteFile(target, []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}

				if kind == hardLinkName {
					err = os.Link(target, lock)
				} else {
					err = os.Symlink(target, lock)
				}
			}

			if err != nil {
				t.Fatal(err)
			}

			if _, err = w.Run(ctx, RunOptions{Offline: true}, nil); err == nil {
				t.Fatal("accepted invalid lock")
			}
		})
	}

	root, o := fixture(t)
	ctx := context.Background()

	plan, err := PlanInputs(ctx, root, o)
	if err != nil {
		t.Fatal(err)
	}

	w, err := Stage(ctx, plan, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	link := filepath.Join(t.TempDir(), "link")
	if err = os.Symlink(w.Path(), link); err != nil {
		t.Fatal(err)
	}

	if _, err = OpenWorkspace(ctx, link, plan); err == nil {
		t.Fatal("accepted linked workspace")
	}
}
