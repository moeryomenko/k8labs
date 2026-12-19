package firmware

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEFIListMatchesCommittedHeader(t *testing.T) {
	der, err := ReadCertificate("../../firmware/k8labs-uefi-db.crt")
	if err != nil {
		t.Fatal(err)
	}

	if len(der) < 500 || der[0] != 0x30 {
		t.Fatal("bad certificate")
	}

	blob, err := SignatureList([][]byte{der})
	if err != nil {
		t.Fatal(err)
	}

	if int(binary.LittleEndian.Uint32(blob[16:])) != len(blob) ||
		int(binary.LittleEndian.Uint32(blob[24:])) != len(der)+16 {
		t.Fatal("wrong EFI geometry")
	}

	header, err := Header([]NamedList{{"K8LABS_PK_ESL", blob}, {"K8LABS_KEK_ESL", blob}, {"K8LABS_DB_ESL", blob}})
	if err != nil {
		t.Fatal(err)
	}

	want, err := os.ReadFile("../../firmware/edk2/K8LabsEnrollKeys/K8LabsSecureBootKeys.h")
	if err != nil {
		t.Fatal(err)
	}

	if header != string(want) {
		t.Fatal("generated header differs from committed file")
	}
}

func TestEFIValidation(t *testing.T) {
	got, err := GUID(CertX509GUID)
	if err != nil || !bytes.Equal(got[:8], []byte{0xa1, 0x59, 0xc0, 0xa5, 0xe4, 0x94, 0xa7, 0x4a}) {
		t.Fatalf("GUID %x %v", got, err)
	}

	if _, err = GUID("bad"); err == nil {
		t.Fatal("bad GUID")
	}

	if _, err = SignatureList(nil); err == nil {
		t.Fatal("empty list")
	}

	if _, err = SignatureList([][]byte{{1}, {1, 2}}); err == nil {
		t.Fatal("mixed sizes")
	}

	if _, err = Header([]NamedList{{"x", nil}}); err == nil {
		t.Fatal("empty header")
	}
}

func TestWireOfflineAndPreserveUnknownDriver(t *testing.T) {
	root := t.TempDir()
	driver := t.TempDir()

	base := filepath.Join(root, "OvmfPkg", "CloudHv")
	if err := os.MkdirAll(base, 0o700); err != nil {
		t.Fatal(err)
	}

	dsc := filepath.Join(base, "CloudHvX64.dsc")
	fdf := filepath.Join(base, "CloudHvX64.fdf")

	if err := os.WriteFile(dsc, []byte(dscAnchor+"!endif\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(fdf, []byte(fdfAnchor+"!endif\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(driver, "K8LabsSecureBootKeys.h"), []byte("header"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := Wire(root, driver); err != nil {
		t.Fatal(err)
	}

	if err := Wire(root, driver); err != nil {
		t.Fatal(err)
	}

	content, err := os.ReadFile(fdf)
	if err != nil || strings.Count(string(content), driverINF) != 1 {
		t.Fatalf("FDF %s %v", content, err)
	}

	extra := filepath.Join(root, "OvmfPkg", "K8LabsEnrollKeys", "unknown")
	if err = os.WriteFile(extra, []byte("preserve"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err = Wire(root, driver); err == nil {
		t.Fatal("accepted unknown driver file")
	}

	if b, err := os.ReadFile(extra); err != nil || string(b) != "preserve" {
		t.Fatal("unknown file changed")
	}
}

func TestWireMissingAnchorDoesNotCopyDriver(t *testing.T) {
	root := t.TempDir()
	driver := t.TempDir()

	base := filepath.Join(root, "OvmfPkg", "CloudHv")
	if err := os.MkdirAll(base, 0o700); err != nil {
		t.Fatal(err)
	}

	for _, p := range []string{"CloudHvX64.dsc", "CloudHvX64.fdf"} {
		if err := os.WriteFile(filepath.Join(base, p), []byte("no anchor\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.WriteFile(filepath.Join(driver, "K8LabsSecureBootKeys.h"), []byte("header"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := Wire(root, driver); err == nil {
		t.Fatal("accepted missing anchors")
	}

	if _, err := os.Stat(filepath.Join(root, "OvmfPkg", "K8LabsEnrollKeys")); !os.IsNotExist(err) {
		t.Fatal("created driver on invalid input")
	}
}
