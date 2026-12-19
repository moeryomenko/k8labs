// Command archive extracts only the two pinned CAPH source files.
package main

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
)

func extract(archive, dest string) (result error) {
	// #nosec G703 -- ARCHIVE is the exact source file chosen by the caller.
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, f.Close()) }()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, gz.Close()) }()
	limited := &io.LimitedReader{R: gz, N: (256 << 20) + 1}
	tr := tar.NewReader(limited)
	names := map[string]string{
		"cluster-api-hypervisor-0.3.17/internal/ch/client.go":  "client.go",
		"cluster-api-hypervisor-0.3.17/internal/ch/process.go": "process.go",
	}
	found := map[string][]byte{}
	for {
		h, e := tr.Next()
		if errors.Is(e, io.EOF) {
			break
		}
		if e != nil {
			return e
		}
		name, ok := names[h.Name]
		if !ok {
			continue
		}
		if _, exists := found[name]; exists {
			return fmt.Errorf("duplicate archive member %s", h.Name)
		}
		if h.Typeflag != tar.TypeReg {
			return fmt.Errorf("nonregular archive member %s", h.Name)
		}
		if h.Size < 0 || h.Size > 100000 {
			return fmt.Errorf("invalid archive member size %s", h.Name)
		}
		b, e := io.ReadAll(io.LimitReader(tr, h.Size+1))
		if e != nil {
			return e
		}
		if int64(len(b)) != h.Size {
			return io.ErrUnexpectedEOF
		}
		found[name] = b
	}
	if _, err := io.Copy(io.Discard, limited); err != nil {
		return err
	}
	if limited.N == 0 {
		return errors.New("expanded archive exceeds limit")
	}
	if len(found) != len(names) {
		return errors.New("required archive members missing")
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, root.Close()) }()
	for _, name := range []string{"client.go", "process.go"} {
		if err := root.WriteFile(name, found[name], 0o600); err != nil {
			return err
		}
	}
	return nil
}

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: archive ARCHIVE DEST")
		os.Exit(2)
	}
	if err := extract(os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
