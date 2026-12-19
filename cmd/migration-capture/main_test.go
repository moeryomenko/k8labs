package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func compare(path string, a, b any) error {
	switch x := a.(type) {
	case float64:
		y, ok := b.(float64)
		if !ok || math.Abs(x-y) > 1e-9*math.Max(1, math.Max(math.Abs(x), math.Abs(y))) {
			return fmt.Errorf("%s: %v != %v", path, a, b)
		}
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return fmt.Errorf("%s: object shape differs", path)
		}

		for k, v := range x {
			w, ok := y[k]
			if !ok {
				return fmt.Errorf("%s: missing %s", path, k)
			}

			if err := compare(path+"/"+k, v, w); err != nil {
				return err
			}
		}
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return fmt.Errorf("%s: array shape differs", path)
		}

		for i := range x {
			if err := compare(fmt.Sprintf("%s/%d", path, i), x[i], y[i]); err != nil {
				return err
			}
		}
	default:
		if !reflect.DeepEqual(a, b) {
			return fmt.Errorf("%s: %v != %v", path, a, b)
		}
	}

	return nil
}

func compareFiles(name string, a, b []byte) error {
	if bytes.Equal(a, b) {
		return nil
	}

	if strings.HasSuffix(name, ".json") {
		var x, y any
		if err := json.Unmarshal(a, &x); err != nil {
			return err
		}

		if err := json.Unmarshal(b, &y); err != nil {
			return err
		}

		return compare(name, x, y)
	}

	if name == "synthetic/cpu-limits/analysis/summary.csv" {
		x, err := csv.NewReader(bytes.NewReader(a)).ReadAll()
		if err != nil {
			return err
		}

		y, err := csv.NewReader(bytes.NewReader(b)).ReadAll()
		if err != nil {
			return err
		}

		if len(x) != len(y) {
			return fmt.Errorf("CSV rows differ")
		}

		for i := range x {
			if len(x[i]) != len(y[i]) {
				return fmt.Errorf("CSV columns differ")
			}

			for j, v := range x[i] {
				w := y[i][j]
				if v == w {
					continue
				}

				if i > 0 && j == 13 {
					if err := compareFiles("parameters.json", []byte(v), []byte(w)); err != nil {
						return err
					}

					continue
				}

				u, e1 := strconv.ParseFloat(v, 64)

				z, e2 := strconv.ParseFloat(w, 64)
				if e1 != nil || e2 != nil || math.Abs(u-z) > 1e-9*math.Max(1, math.Max(math.Abs(u), math.Abs(z))) {
					return fmt.Errorf("CSV %d:%d %q != %q", i, j, v, w)
				}
			}
		}

		return nil
	}

	return fmt.Errorf("%s differs bytewise", name)
}

func TestCaptureRegeneratesAll22WithoutReadingReferences(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(t.TempDir(), "capture")
	if err = generate(context.Background(), root, out); err != nil {
		t.Fatal(err)
	}

	expected := filepath.Join(root, "testdata", "migration", "reference")
	count := 0

	err = filepath.WalkDir(expected, func(path string, d os.DirEntry, e error) error {
		if e != nil {
			return e
		}

		if d.IsDir() {
			return nil
		}

		name, e := filepath.Rel(expected, path)
		if e != nil {
			return e
		}

		a, e := os.ReadFile(filepath.Join(out, name))
		if e != nil {
			return e
		}

		b, e := os.ReadFile(path)
		if e != nil {
			return e
		}

		if e := compareFiles(filepath.ToSlash(name), a, b); e != nil {
			return e
		}

		count++

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if count != 22 {
		t.Fatalf("checked %d files", count)
	}

	again := filepath.Join(t.TempDir(), "capture")
	if err = generate(context.Background(), root, again); err != nil {
		t.Fatal(err)
	}

	err = filepath.WalkDir(out, func(path string, d os.DirEntry, e error) error {
		if e != nil {
			return e
		}

		if d.IsDir() {
			return nil
		}

		name, e := filepath.Rel(out, path)
		if e != nil {
			return e
		}

		a, e := os.ReadFile(path)
		if e != nil {
			return e
		}

		b, e := os.ReadFile(filepath.Join(again, name))
		if e != nil {
			return e
		}

		if !bytes.Equal(a, b) {
			return fmt.Errorf("capture is nondeterministic: %s", name)
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if err = generate(context.Background(), root, out); err == nil {
		t.Fatal("existing output accepted")
	}
}

func TestCaptureRevisionGuardWithoutGit(t *testing.T) {
	root := t.TempDir()
	out := filepath.Join(root, "out")

	wrong := func(context.Context, string) (string, error) { return "different", nil }
	if err := capture(context.Background(), root, out, wrong); err == nil {
		t.Fatal("wrong revision accepted")
	}

	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatal("wrong revision wrote output")
	}

	expected := func(context.Context, string) (string, error) { return base, nil }
	if err := capture(context.Background(), root, out, expected); err == nil || !os.IsNotExist(err) {
		t.Fatalf("missing lock error=%v", err)
	}

	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatal("missing lock wrote output")
	}
}

func TestOriginalProvenanceManifestIsPinned(t *testing.T) {
	b, err := os.ReadFile("../../testdata/migration/ORIGINAL-SHA256SUMS")
	if err != nil {
		t.Fatal(err)
	}

	got := fmt.Sprintf("%x", sha256.Sum256(b))
	if got != "caf7fe7ed8a36ccf416d180de703a07264f79386fa4dc7abffff4790a76d938b" {
		t.Fatalf("original manifest digest %s", got)
	}
}
