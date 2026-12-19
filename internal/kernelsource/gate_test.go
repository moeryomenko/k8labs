package kernelsource

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func source(t *testing.T, root string, n int) {
	t.Helper()

	files := []struct{ name, content string }{
		{"include/uapi/linux/bpf.h", "#define BPF_F_ARENA_SCALAR 1\n"},
		{"arch/x86/net/bpf_jit_comp.c", "bpf_jit_supports_arena_scalar\n"},
		{"kernel/sched/ext/internal.h", "sub_cid_sched_updated\n"},
	}
	for _, f := range files[:n] {
		path := filepath.Join(root, f.name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(path, []byte(f.content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStatesAndSourceGate(t *testing.T) {
	pin := Default()

	for _, tc := range []struct {
		count int
		state string
	}{{0, "missing"}, {1, "partial"}, {3, "complete"}} {
		t.Run(tc.state, func(t *testing.T) {
			root := t.TempDir()
			source(t, root, tc.count)

			r, err := Inspect(root, pin)
			if err != nil || r.State != tc.state {
				t.Fatalf("state=%s err=%v", r.State, err)
			}

			issues := Check(context.Background(), root, pin)
			if (len(issues) == 0) != (tc.count == 3) {
				t.Fatalf("issues %v", issues)
			}
		})
	}
}

func TestGitMismatch(t *testing.T) {
	root := t.TempDir()
	source(t, root, 3)

	dir := filepath.Join(root, ".git", "refs", "heads")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(root, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, "main"), []byte(strings.Repeat("0", 40)), 0o600); err != nil {
		t.Fatal(err)
	}

	issues := Check(context.Background(), root, Default())
	if len(issues) != 1 || !strings.Contains(issues[0], "HEAD") {
		t.Fatalf("issues %v", issues)
	}
}

func TestPinnedYAMLAndMissingInput(t *testing.T) {
	p, err := Load("../../kernel_source_pinned.yaml")
	if err != nil || p.Commit != Commit || p.Tag != Tag {
		t.Fatalf("pin %+v %v", p, err)
	}

	if _, err = Load(filepath.Join(t.TempDir(), "absent")); err == nil {
		t.Fatal("accepted missing explicit pin")
	}

	p.Interfaces[0].File = "../escape"
	if _, err = Inspect(t.TempDir(), p); err == nil {
		t.Fatal("accepted escaping interface")
	}
}

func TestPinOnlyRejectsInvalidInputs(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Pin)
	}{{"missing path", func(p *Pin) { p.Interfaces[0].File = ""; p.Interfaces[0].Path = "" }}, {"escaping path", func(p *Pin) { p.Interfaces[0].File = "../escape" }}, {"invalid regex", func(p *Pin) { p.Interfaces[0].Pattern = "[" }}} {
		t.Run(tc.name, func(t *testing.T) {
			p := Default()
			tc.change(&p)

			if len(Check(context.Background(), "", p)) == 0 {
				t.Fatal("accepted invalid pin")
			}
		})
	}

	for _, raw := range []string{"", "null", "[]", "{}", "bad: ["} {
		path := filepath.Join(t.TempDir(), "pin.yaml")
		if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}

		if _, err := Load(path); err == nil {
			t.Fatalf("accepted invalid pin %q", raw)
		}
	}
}

func TestDefaultDiscoversPinnedYAML(t *testing.T) {
	dir := t.TempDir()

	data := []byte("pinned_commit: 1111111111111111111111111111111111111111\npinned_tag: local\nrequired_interfaces: []\n")
	if err := os.WriteFile(filepath.Join(dir, "kernel_source_pinned.yaml"), data, 0o600); err != nil {
		t.Fatal(err)
	}

	t.Chdir(dir)

	p, err := Load("")
	if err != nil || p.Tag != "local" || p.Commit != strings.Repeat("1", 40) {
		t.Fatalf("pin %+v err=%v", p, err)
	}
}

func TestUnreadableGitHEADFailsClosed(t *testing.T) {
	root := t.TempDir()
	source(t, root, 3)

	if err := os.Mkdir(filepath.Join(root, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}

	issues := Check(context.Background(), root, Default())
	if len(issues) != 1 || !strings.Contains(issues[0], "cannot verify kernel source HEAD") {
		t.Fatalf("issues %v", issues)
	}
}
