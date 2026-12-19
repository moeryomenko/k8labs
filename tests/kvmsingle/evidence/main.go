//go:build linux

// evidence exports only bounded, redacted JSON from a verified clean run.
package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func allowedArtifacts() map[string]bool {
	return map[string]bool{
		"result.json":             true,
		"failure.json":            true,
		"binding.json":            true,
		"least/observations.json": true,
		"most/observations.json":  true,
		"least/pods-journal.json": true,
		"most/pods-journal.json":  true,
		"least/ready.json":        true,
		"most/ready.json":         true,
		"least/pods-intent.json":  true,
		"most/pods-intent.json":   true,
	}
}

func safe(v any) bool {
	switch x := v.(type) {
	case map[string]any:
		return safeMap(x)
	case []any:
		return safeSlice(x)
	case string:
		return !unsafeString(x)
	}

	return true
}

func safeMap(x map[string]any) bool {
	for k, item := range x {
		if unsafeKey(k) || !safe(item) {
			return false
		}
	}

	return true
}

func unsafeKey(k string) bool {
	key := strings.ToLower(k)
	for _, bad := range []string{"token", "kubeconfig", "password", "authorization", "client-key", "private_key", "certificate-authority-data", "client-certificate-data"} {
		if strings.Contains(key, bad) {
			return true
		}
	}

	return false
}

func safeSlice(x []any) bool {
	for _, item := range x {
		if !safe(item) {
			return false
		}
	}

	return true
}

func unsafeString(x string) bool {
	return strings.Contains(x, "-----BEGIN ") || strings.Contains(x, "Bearer ")
}

func extract(serial io.Reader, dir string) (result error) {
	allowed := allowedArtifacts()

	all, err := readSerialEvidence(serial)
	if err != nil {
		return err
	}

	s := bufio.NewScanner(bytes.NewReader(all))
	s.Buffer(make([]byte, 4096), 2<<20)

	files := map[string][]byte{}

	deleted, exported, err := readExportRecords(allowed, s, files)
	if err != nil {
		return err
	}

	if err := validateExportSet(s, files, deleted, exported); err != nil {
		return err
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}

	defer func() {
		if e := root.Close(); e != nil {
			result = errors.Join(result, e)
		}
	}()

	return writeExtractedEvidence(root, files)
}

func readSerialEvidence(serial io.Reader) ([]byte, error) {
	all, err := io.ReadAll(io.LimitReader(serial, (16<<20)+1))
	if err != nil {
		return nil, err
	}

	if len(all) > 16<<20 {
		return nil, errors.New("serial evidence too large")
	}

	return all, nil
}

func writeExtractedEvidence(root *os.Root, files map[string][]byte) error {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}

	sort.Strings(names)

	var checksums strings.Builder

	for _, name := range names {
		data := files[name]
		if err := writeEvidenceFile(root, filepath.FromSlash(name), data); err != nil {
			return err
		}

		sum := sha256.Sum256(data)
		fmt.Fprintf(&checksums, "%x  %s\n", sum, name)
	}

	return writeChecksumManifest(root, checksums.String())
}

func writeEvidenceFile(root *os.Root, dest string, data []byte) error {
	if e := root.MkdirAll(filepath.Dir(dest), 0o700); e != nil {
		return e
	}

	f, e := root.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if e != nil {
		return e
	}

	_, e = f.Write(data)
	if e == nil {
		e = f.Sync()
	}

	closeErr := f.Close()

	if e != nil {
		return e
	}

	if closeErr != nil {
		return closeErr
	}

	return nil
}

func writeChecksumManifest(root *os.Root, checksums string) error {
	manifest, e := root.OpenFile("SHA256SUMS", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if e != nil {
		return e
	}

	_, e = manifest.WriteString(checksums)
	if e == nil {
		e = manifest.Sync()
	}

	closeErr := manifest.Close()

	if e != nil {
		return e
	}

	if closeErr != nil {
		return closeErr
	}

	return nil
}

func readExportRecords(
	allowed map[string]bool,
	s *bufio.Scanner,
	files map[string][]byte,
) (clusterDeleted, exportComplete bool, resultErr error) {
	deleted, exported := false, false

	for s.Scan() {
		line := strings.TrimSuffix(s.Text(), "\r")
		if line == "SINGLE-PASS cluster-deleted" {
			deleted = true
		}

		if line == "SINGLE-PASS artifact-export" {
			exported = true
		}

		if !strings.HasPrefix(line, "SINGLE-ARTIFACT ") {
			continue
		}

		if !deleted {
			return false, false, errors.New("artifact before verified cleanup")
		}

		parts := strings.SplitN(line, " ", 4)
		if len(parts) != 4 || !allowed[parts[1]] || files[parts[1]] != nil {
			return false, false, errors.New("invalid artifact name")
		}

		if err := decodeExportedArtifact(files, parts); err != nil {
			return false, false, err
		}
	}

	return deleted, exported, nil
}

func validateExportSet(s *bufio.Scanner, files map[string][]byte, deleted, exported bool) error {
	if e := s.Err(); e != nil {
		return e
	}

	success := len(files) == 10 && files["result.json"] != nil && files["failure.json"] == nil

	failure := len(files) == 1 && files["failure.json"] != nil
	if !deleted || !exported || (!success && !failure) {
		return errors.New("missing verified artifacts")
	}

	return nil
}

func decodeExportedArtifact(files map[string][]byte, parts []string) error {
	data, e := base64.StdEncoding.DecodeString(parts[3])
	if e != nil || len(data) == 0 || len(data) > 1<<20 {
		return errors.New("invalid artifact payload")
	}

	sum := sha256.Sum256(data)
	if fmt.Sprintf("%x", sum) != parts[2] {
		return errors.New("artifact checksum mismatch")
	}

	var obj any

	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()

	if e := decoder.Decode(&obj); e != nil {
		return e
	}

	var extra any
	if e = decoder.Decode(&extra); !errors.Is(e, io.EOF) || !safe(obj) {
		return errors.New("unsafe artifact JSON")
	}

	files[parts[1]] = data

	return nil
}

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "expected serial log and private output directory")
		os.Exit(2)
	}
	// #nosec G703 -- The caller selects the exact serial log to read.
	f, e := os.Open(os.Args[1])
	if e == nil {
		e = errors.Join(extract(f, os.Args[2]), f.Close())
	}

	if e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
