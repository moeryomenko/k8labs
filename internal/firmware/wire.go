package firmware

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const driverINF = "OvmfPkg/K8LabsEnrollKeys/K8LabsEnrollKeys.inf"
const dscAnchor = "  OvmfPkg/EnrollDefaultKeys/EnrollDefaultKeys.inf\n"
const fdfAnchor = "  INF  SecurityPkg/VariableAuthenticated/SecureBootConfigDxe/SecureBootConfigDxe.inf\n"

func WireDSC(text string) (string, error) {
	if strings.Contains(text, driverINF) {
		return text, nil
	}
	if !strings.Contains(text, dscAnchor) {
		return "", errors.New("DSC anchor not found")
	}
	return strings.Replace(text, dscAnchor, dscAnchor+"  "+driverINF+"\n", 1), nil
}
func WireFDF(text string) (string, error) {
	if strings.Contains(text, "INF  "+driverINF) {
		return text, nil
	}
	if !strings.Contains(text, fdfAnchor) {
		return "", errors.New("FDF anchor not found")
	}
	return strings.Replace(text, fdfAnchor, fdfAnchor+"  INF  "+driverINF+"\n", 1), nil
}

// Wire validates the two firmware manifests before touching the destination.
// Existing driver trees must match exactly; unrelated data is never removed.
func Wire(root, source string) error {
	if !filepath.IsAbs(root) || !filepath.IsAbs(source) {
		return errors.New("absolute EDK2 and driver paths required")
	}
	for _, path := range []string{root, source} {
		realValue, err := filepath.EvalSymlinks(path)
		if err != nil || realValue != filepath.Clean(path) {
			return errors.New("linked or invalid input directory")
		}
	}
	dsc := filepath.Join(root, "OvmfPkg", "CloudHv", "CloudHvX64.dsc")
	fdf := filepath.Join(root, "OvmfPkg", "CloudHv", "CloudHvX64.fdf")
	for _, path := range []string{filepath.Join(root, "OvmfPkg"), filepath.Dir(dsc), dsc, fdf} {
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil || resolved != path {
			return errors.New("linked or invalid firmware path")
		}
	}
	read := func(p string) ([]byte, error) {
		i, e := os.Lstat(p)
		if e != nil {
			return nil, e
		}
		if !i.Mode().IsRegular() {
			return nil, errors.New("firmware input is not a regular file")
		}
		return os.ReadFile(p)
	}
	a, err := read(dsc)
	if err != nil {
		return err
	}
	b, err := read(fdf)
	if err != nil {
		return err
	}
	newA, err := WireDSC(string(a))
	if err != nil {
		return err
	}
	newB, err := WireFDF(string(b))
	if err != nil {
		return err
	}
	files := map[string][]byte{}
	err = filepath.WalkDir(source, func(p string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return errors.New("driver includes nonregular file")
		}
		rel, e := filepath.Rel(source, p)
		if e != nil {
			return e
		}
		v, e := read(p)
		if e == nil {
			files[rel] = v
		}
		return e
	})
	if err != nil {
		return err
	}
	if len(files["K8LabsSecureBootKeys.h"]) == 0 {
		return errors.New("missing generated key header")
	}
	target := filepath.Join(root, "OvmfPkg", "K8LabsEnrollKeys")
	if i, e := os.Lstat(target); e == nil {
		if !i.IsDir() || i.Mode()&os.ModeSymlink != 0 {
			return errors.New("invalid existing driver")
		}
		seen := map[string]bool{}
		e = filepath.WalkDir(target, func(p string, d fs.DirEntry, e error) error {
			if e != nil {
				return e
			}
			if d.IsDir() {
				return nil
			}
			if !d.Type().IsRegular() {
				return errors.New("linked existing driver")
			}
			rel, e := filepath.Rel(target, p)
			if e != nil {
				return e
			}
			want, ok := files[rel]
			if !ok {
				return errors.New("existing driver differs")
			}
			got, e := read(p)
			if e != nil || !bytes.Equal(got, want) {
				return errors.New("existing driver differs")
			}
			seen[rel] = true
			return nil
		})
		if e != nil {
			return e
		}
		if len(seen) != len(files) {
			return errors.New("existing driver differs")
		}
	} else if !os.IsNotExist(e) {
		return e
	} else {
		if e := os.Mkdir(target, 0o700); e != nil {
			return e
		}
		for rel, data := range files {
			dest := filepath.Join(target, rel)
			if e := os.MkdirAll(filepath.Dir(dest), 0o700); e != nil {
				return e
			}
			f, e := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if e != nil {
				return e
			}
			_, e = f.Write(data)
			if e == nil {
				e = f.Sync()
			}
			ce := f.Close()
			if e == nil {
				e = ce
			}
			if e != nil {
				return e
			}
		}
	}
	write := func(path, text string) (result error) {
		f, e := os.CreateTemp(filepath.Dir(path), ".enroll-")
		if e != nil {
			return e
		}
		tmp := f.Name()
		defer func() {
			if e := os.Remove(tmp); e != nil && !errors.Is(e, os.ErrNotExist) {
				result = errors.Join(result, e)
			}
		}()
		info, e := os.Stat(path)
		if e == nil {
			e = f.Chmod(info.Mode().Perm())
		}
		if e == nil {
			_, e = f.WriteString(text)
		}
		if e == nil {
			e = f.Sync()
		}
		ce := f.Close()
		if e == nil {
			e = ce
		}
		if e != nil {
			return e
		}
		return os.Rename(tmp, path)
	}
	if err = write(dsc, newA); err != nil {
		return fmt.Errorf("DSC: %w", err)
	}
	if err = write(fdf, newB); err != nil {
		return fmt.Errorf("FDF: %w", err)
	}
	return nil
}
