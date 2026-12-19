package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestHelpCLI(t *testing.T) {
	cmd := exec.Command("go", "run", ".", "--help")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("help failed: %s %v", output, err)
	}
}

func TestOfflineEvidence(t *testing.T) {
	hash := strings.Repeat("a", 64)
	id := identity{
		Scheduler:     "scx_mavd",
		BinarySHA256:  hash,
		KernelRelease: "7.3.0-test",
		BTFSHA256:     strings.Repeat("b", 64),
		BootID:        "01234567-89ab-cdef-0123-456789abcdef",
	}

	missing, err := evaluate(nil, id)
	if err != nil || missing.ObservationsComplete || missing.Eligible || missing.Checks["verifier"] != statusUnverified {
		t.Fatal(missing, err)
	}

	rec := record{Format: "k8labs.scheduler-runtime-observation/v1", Identity: id, Checks: map[string]observation{}}
	for _, name := range runtimeChecks() {
		rec.Checks[name] = observation{Status: passLabel, EvidenceSHA256: hash}
	}

	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}

	got, err := evaluate(raw, id)
	if err != nil || !got.ObservationsComplete || got.Eligible {
		t.Fatal(got, err)
	}

	badID := id

	badID.BootID = "01234567-89ab-cdef-0123-456789abcdee"
	if _, err = evaluate(raw, badID); err == nil {
		t.Fatal("accepted boot drift")
	}

	badID = id

	badID.BTFSHA256 = strings.Repeat("c", 64)
	if _, err = evaluate(raw, badID); err == nil {
		t.Fatal("accepted BTF drift")
	}

	delete(rec.Checks, "detach")
	raw, _ = json.Marshal(rec)

	got, err = evaluate(raw, id)
	if err != nil || got.ObservationsComplete || got.Checks["detach"] != statusUnverified {
		t.Fatal(got, err)
	}

	rec.Checks["detach"] = observation{Status: "fail", EvidenceSHA256: hash}
	raw, _ = json.Marshal(rec)

	got, err = evaluate(raw, id)
	if err != nil || got.ObservationsComplete || got.Checks["detach"] != "fail" {
		t.Fatal(got, err)
	}

	if _, err = evaluate([]byte(strings.Replace(string(raw), `"format":`, `"format":"extra","format":`, 1)), id); err == nil {
		t.Fatal("accepted duplicate key")
	}
}

func TestEvidenceFiles(t *testing.T) {
	hash := strings.Repeat("a", 64)
	id := identity{
		Scheduler:     "scx_mlfq",
		BinarySHA256:  hash,
		KernelRelease: "test",
		BTFSHA256:     hash,
		BootID:        "01234567-89ab-cdef-0123-456789abcdef",
	}
	sum := sha256.Sum256([]byte("evidence"))
	digest := fmt.Sprintf("%x", sum)
	rec := record{Format: "k8labs.scheduler-runtime-observation/v1", Identity: id, Checks: map[string]observation{}}
	dir := t.TempDir()

	for _, name := range runtimeChecks() {
		rec.Checks[name] = observation{Status: passLabel, EvidenceSHA256: digest}
		if err := os.WriteFile(filepath.Join(dir, name), []byte("evidence"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}

	r, err := evaluate(raw, id)
	if err != nil {
		t.Fatal(err)
	}

	if err = verifyFiles(raw, dir, &r); err != nil || !r.ObservationsComplete || r.Eligible {
		t.Fatal(r, err)
	}

	if err = os.Remove(filepath.Join(dir, "detach")); err != nil {
		t.Fatal(err)
	}

	if err = verifyFiles(raw, dir, &r); err != nil || r.ObservationsComplete || r.Checks["detach"] != statusUnverified {
		t.Fatal(r, err)
	}

	if err = os.WriteFile(filepath.Join(dir, "detach"), []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err = verifyFiles(raw, dir, &r); err == nil {
		t.Fatal("accepted altered evidence")
	}
}
