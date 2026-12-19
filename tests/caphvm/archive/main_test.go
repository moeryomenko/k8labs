package main

import (
	"archive/tar"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

func TestArchiveRejectsDuplicateMissingAndLinks(t *testing.T) {
	const prefix = "cluster-api-hypervisor-0.3.17/internal/ch/"
	for _, tc := range []struct {
		name    string
		members []struct {
			name string
			kind byte
		}
		valid bool
	}{
		{"valid", []struct {
			name string
			kind byte
		}{{prefix + "client.go", tar.TypeReg}, {prefix + "process.go", tar.TypeReg}}, true},
		{"missing", []struct {
			name string
			kind byte
		}{{prefix + "client.go", tar.TypeReg}}, false},
		{"duplicate", []struct {
			name string
			kind byte
		}{{prefix + "client.go", tar.TypeReg}, {prefix + "client.go", tar.TypeReg}, {prefix + "process.go", tar.TypeReg}}, false},
		{"link", []struct {
			name string
			kind byte
		}{{prefix + "client.go", tar.TypeSymlink}, {prefix + "process.go", tar.TypeReg}}, false},
		{"traversal", []struct {
			name string
			kind byte
		}{{prefix + "../client.go", tar.TypeReg}, {prefix + "process.go", tar.TypeReg}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "a.tgz")

			f, e := os.Create(path)
			if e != nil {
				t.Fatal(e)
			}

			gz := gzip.NewWriter(f)
			tw := tar.NewWriter(gz)

			for _, m := range tc.members {
				h := &tar.Header{Name: m.name, Mode: 0o600, Typeflag: m.kind}
				if m.kind == tar.TypeSymlink {
					h.Linkname = "target"
				} else {
					h.Size = 1
				}

				if e = tw.WriteHeader(h); e != nil {
					t.Fatal(e)
				}

				if h.Size > 0 {
					if _, e = tw.Write([]byte("x")); e != nil {
						t.Fatal(e)
					}
				}
			}

			if e = tw.Close(); e != nil {
				t.Fatal(e)
			}

			if e = gz.Close(); e != nil {
				t.Fatal(e)
			}

			if e = f.Close(); e != nil {
				t.Fatal(e)
			}

			dest := filepath.Join(dir, "out")
			if e = os.Mkdir(dest, 0o700); e != nil {
				t.Fatal(e)
			}

			e = extract(path, dest)
			if (e == nil) != tc.valid {
				t.Fatalf("valid=%v err=%v", tc.valid, e)
			}

			if !tc.valid {
				entries, e := os.ReadDir(dest)
				if e != nil || len(entries) != 0 {
					t.Fatalf("invalid archive wrote files: %v %v", entries, e)
				}
			}
		})
	}
}

func TestArchiveRejectsTruncationAndChecksumFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "archive.tgz")

	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}

	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)

	for _, name := range []string{"client.go", "process.go"} {
		h := &tar.Header{Name: "cluster-api-hypervisor-0.3.17/internal/ch/" + name, Mode: 0o600, Size: 1}
		if err = tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}

		if _, err = tw.Write([]byte("x")); err != nil {
			t.Fatal(err)
		}
	}

	if err = tw.Close(); err != nil {
		t.Fatal(err)
	}

	if err = gz.Close(); err != nil {
		t.Fatal(err)
	}

	if err = f.Close(); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		data []byte
	}{{"truncated", raw[:len(raw)-3]}, {"checksum", append(append([]byte(nil), raw[:len(raw)-8]...), append([]byte{raw[len(raw)-8] ^ 0xff}, raw[len(raw)-7:]...)...)}} {
		t.Run(tc.name, func(t *testing.T) {
			input := filepath.Join(t.TempDir(), "bad")
			if err := os.WriteFile(input, tc.data, 0o600); err != nil {
				t.Fatal(err)
			}

			dest := t.TempDir()
			if err := extract(input, dest); err == nil {
				t.Fatal("corrupt gzip accepted")
			}

			entries, err := os.ReadDir(dest)
			if err != nil || len(entries) != 0 {
				t.Fatal("corrupt gzip wrote files")
			}
		})
	}
}
