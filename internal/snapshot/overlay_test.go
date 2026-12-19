package snapshot

import (
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func qcow2V2Fixture(backing string) []byte {
	content := make([]byte, 512)
	copy(content, qcow2Magic)
	binary.BigEndian.PutUint32(content[4:8], 2)
	copy(content[8:], backing)
	content[8+len(backing)] = 0

	return content
}

func qcow2V3Fixture(backing, format string) []byte {
	content := make([]byte, 512)
	copy(content, qcow2Magic)
	binary.BigEndian.PutUint32(content[4:8], 3)
	binary.BigEndian.PutUint64(content[8:16], qcow2V3HeaderBytes)
	binary.BigEndian.PutUint32(content[16:20], uint32(len(backing)))
	copy(content[qcow2V3HeaderBytes:], backing)

	if format == "" {
		return content
	}

	extended := ((qcow2V3HeaderBytes + len(backing) + 7) / 8) * 8
	binary.BigEndian.PutUint64(content[88:96], uint64(extended))
	binary.BigEndian.PutUint32(content[extended:extended+4], 1)
	binary.BigEndian.PutUint32(content[extended+4:extended+8], uint32(len(format)))
	copy(content[extended+8:], format)

	return content
}

func writeSnapshotTestFile(t *testing.T, path string, content []byte) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReadQcow2HeaderVariants(t *testing.T) {
	dir := t.TempDir()
	id := fixtureSnapshotID

	cases := []struct {
		name       string
		content    []byte
		found      bool
		backing    *string
		format     *string
		errContain string
	}{
		{
			name:    "v2 inline backing",
			content: qcow2V2Fixture("../snapshots/" + id + "/vm-md-0.qcow2"),
			found:   true,
			backing: ptr("../snapshots/" + id + "/vm-md-0.qcow2"),
		},
		{
			name:    "v3 backing and format",
			content: qcow2V3Fixture("/var/lib/k8labs/k8labs/snapshots/"+id+"/vm-md-0.qcow2", "qcow2"),
			found:   true,
			backing: ptr("/var/lib/k8labs/k8labs/snapshots/" + id + "/vm-md-0.qcow2"),
			format:  ptr("qcow2"),
		},
		{
			name:    "v3 standalone",
			content: qcow2V3Fixture("", ""),
			found:   true,
		},
		{
			name:    "not qcow2",
			content: []byte("not a qcow2 image"),
			found:   false,
		},
		{
			name:       "shorter than header",
			content:    []byte{qcow2Magic[0], qcow2Magic[1], qcow2Magic[2], qcow2Magic[3], 0, 0, 0, 3},
			errContain: "shorter than a qcow2 header (8 bytes read)",
		},
		{
			name:       "unsupported version",
			content:    qcow2VersionFixture(9),
			errContain: "qcow2 format version 9 is not supported",
		},
		{
			name:       "malformed backing offset",
			content:    qcow2BadBackingOffsetFixture(),
			errContain: "qcow2 header has a malformed backing_file_offset field",
		},
		{
			name:       "malformed extended header",
			content:    qcow2BadExtendedFixture(40000),
			errContain: "qcow2 header has a malformed extended_header field",
		},
		{
			name:       "malformed backing format",
			content:    qcow2BadBackingFormatFixture(),
			errContain: "qcow2 header has a malformed backing_file_format field",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(dir, strings.ReplaceAll(tc.name, " ", "-")+".qcow2")
			writeSnapshotTestFile(t, path, tc.content)

			header, found, err := readQcow2Header(path)
			if tc.errContain != "" {
				if err == nil || !strings.Contains(err.Error(), tc.errContain) {
					t.Fatalf("error = %v, want %q", err, tc.errContain)
				}

				return
			}

			if err != nil || found != tc.found {
				t.Fatalf("found=%v err=%v", found, err)
			}

			assertOptionalString(t, "backing", header.backingFile, tc.backing)
			assertOptionalString(t, "format", header.backingFormat, tc.format)

			backing, readErr := ReadBacking(path)
			if readErr != nil {
				t.Fatal(readErr)
			}

			want := ""
			if tc.backing != nil {
				want = *tc.backing
			}

			if backing != want {
				t.Fatalf("ReadBacking = %q, want %q", backing, want)
			}
		})
	}
}

func ptr(value string) *string { return &value }

func assertOptionalString(t *testing.T, label string, got, want *string) {
	t.Helper()

	if (got == nil) != (want == nil) || (got != nil && *got != *want) {
		t.Fatalf("%s = %v, want %v", label, got, want)
	}
}

func TestReadBackingKeepsBoundsDiagnosticsAndSizeCap(t *testing.T) {
	dir := t.TempDir()
	outOfBounds := filepath.Join(dir, "offset.qcow2")
	content := qcow2V3Fixture("../snapshots/"+fixtureSnapshotID+"/vm-node.qcow2", "qcow2")
	binary.BigEndian.PutUint32(content[16:20], 2*1024*1024)
	writeSnapshotTestFile(t, outOfBounds, content)

	if _, err := ReadBacking(outOfBounds); err == nil || !strings.Contains(err.Error(), "malformed backing_file_offset") {
		t.Fatalf("out-of-bounds backing size error = %v", err)
	}

	oversized := filepath.Join(dir, "oversized.qcow2")
	content = make([]byte, qcow2V3HeaderBytes+(1<<20)+16)
	copy(content, qcow2Magic)
	binary.BigEndian.PutUint32(content[4:8], 3)
	binary.BigEndian.PutUint64(content[8:16], qcow2V3HeaderBytes)
	binary.BigEndian.PutUint32(content[16:20], (1<<20)+1)
	writeSnapshotTestFile(t, oversized, content)

	if _, err := ReadBacking(oversized); err == nil || !strings.Contains(err.Error(), "malformed backing_file_size") {
		t.Fatalf("oversized backing name error = %v", err)
	}
}

func qcow2VersionFixture(version uint32) []byte {
	content := qcow2V3Fixture("../snapshots/"+fixtureSnapshotID+"/vm.qcow2", "qcow2")
	binary.BigEndian.PutUint32(content[4:8], version)

	return content
}

func qcow2BadBackingOffsetFixture() []byte {
	content := qcow2V3Fixture("../snapshots/"+fixtureSnapshotID+"/vm.qcow2", "qcow2")
	binary.BigEndian.PutUint64(content[8:16], 40_000)

	return content
}

func qcow2BadExtendedFixture(offset uint64) []byte {
	content := qcow2V3Fixture("../snapshots/"+fixtureSnapshotID+"/vm.qcow2", "qcow2")
	binary.BigEndian.PutUint64(content[88:96], offset)

	return content
}

func qcow2BadBackingFormatFixture() []byte {
	content := qcow2V3Fixture("../snapshots/"+fixtureSnapshotID+"/vm.qcow2", "qcow2")
	extended := binary.BigEndian.Uint64(content[88:96])
	binary.BigEndian.PutUint32(content[extended+4:extended+8], 40000)

	return content
}

func TestSnapshotFromBackingResolvesOnlySnapshotPaths(t *testing.T) {
	id := fixtureSnapshotID
	overlay := "/state/k8labs/overlay/md-0.qcow2"

	cases := []struct {
		backing string
		overlay string
		ids     map[string]bool
		want    string
	}{
		{"../snapshots/" + id + "/vm-node.qcow2", overlay, nil, id},
		{"/var/lib/k8labs/k8labs/snapshots/" + id + "/vm-md-0.qcow2", overlay, nil, id},
		{"../../snapshots/" + id + "/vm.qcow2", overlay, nil, id},
		{"/base/one.qcow2", overlay, nil, ""},
		{"../snapshots/scratch/vm.qcow2", overlay, nil, ""},
		{"", overlay, nil, ""},
		{"../snapshots/" + id + "/vm-node.qcow2", "/agent/state/vms/md-0-root.qcow2", nil, id},
		{"../snapshots/unit/vm-node.qcow2", overlay, map[string]bool{"unit": true}, "unit"},
	}
	for _, tc := range cases {
		if got := snapshotFromBacking(tc.backing, tc.overlay, tc.ids); got != tc.want {
			t.Errorf("snapshotFromBacking(%q, %q) = %q, want %q", tc.backing, tc.overlay, got, tc.want)
		}
	}
}

func TestMachineFromFile(t *testing.T) {
	for _, tc := range []struct{ file, want string }{
		{"vm-k8labs-md-0-abc.qcow2", "k8labs-md-0-abc"},
		{"k8labs-md-0-abc-root.qcow2", "k8labs-md-0-abc"},
		{"vm-.qcow2", ""},
		{"disk.qcow2", "disk"},
	} {
		if got := machineFromFile(tc.file); got != tc.want {
			t.Errorf("machineFromFile(%q) = %q, want %q", tc.file, got, tc.want)
		}
	}
}

func TestScanPinsOverlayHeadersAndProblems(t *testing.T) {
	root := t.TempDir()
	clusterDir := filepath.Join(root, labLabel)
	snapshotDir := filepath.Join(clusterDir, "snapshots")
	overlayDir := filepath.Join(clusterDir, testKeyOverlay)

	id := fixtureSnapshotID
	if err := os.MkdirAll(filepath.Join(snapshotDir, id), 0o700); err != nil {
		t.Fatal(err)
	}

	writeSnapshotTestFile(
		t,
		filepath.Join(overlayDir, "good.qcow2"),
		qcow2V3Fixture("../snapshots/"+id+"/vm-node.qcow2", "qcow2"),
	)
	writeSnapshotTestFile(t, filepath.Join(overlayDir, "v2.qcow2"), qcow2V2Fixture("../snapshots/"+id+"/vm-node.qcow2"))
	writeSnapshotTestFile(t, filepath.Join(overlayDir, "standalone.qcow2"), qcow2V3Fixture("", ""))
	writeSnapshotTestFile(t, filepath.Join(overlayDir, "raw.qcow2"), []byte("not qcow2 at all"))
	writeSnapshotTestFile(
		t,
		filepath.Join(overlayDir, "dangling.qcow2"),
		qcow2V3Fixture("../snapshots/not-an-id/vm-node.qcow2", "qcow2"),
	)
	writeSnapshotTestFile(
		t,
		filepath.Join(overlayDir, "short.qcow2"),
		[]byte{qcow2Magic[0], qcow2Magic[1], qcow2Magic[2], qcow2Magic[3], 0, 0, 0, 0},
	)

	scan := ScanPins(snapshotDir, []string{overlayDir}, map[string]bool{id: true})
	if len(scan.Pins) != 2 {
		t.Fatalf("pins = %+v", scan.Pins)
	}

	for _, pin := range scan.Pins {
		if pin.Snapshot != id || !strings.HasPrefix(pin.Overlay, overlayDir+string(filepath.Separator)) {
			t.Fatalf("unexpected pin %+v", pin)
		}
	}

	if len(scan.Dangling) != 1 || !strings.HasSuffix(scan.Dangling[0].Overlay, "dangling.qcow2") {
		t.Fatalf("dangling = %+v", scan.Dangling)
	}

	if len(scan.Problems) != 1 ||
		!strings.Contains(scan.Problems[0], "snapshot error: ") ||
		!strings.Contains(scan.Problems[0], "shorter than a qcow2 header (8 bytes read)") {
		t.Fatalf("problems = %+v", scan.Problems)
	}
}

func TestScanPinsRejectsSymlinkOverlays(t *testing.T) {
	root := t.TempDir()
	snapshotDir := filepath.Join(root, labLabel, "snapshots")
	overlayDir := filepath.Join(root, labLabel, testKeyOverlay)

	id := fixtureSnapshotID
	if err := os.MkdirAll(filepath.Join(snapshotDir, id), 0o700); err != nil {
		t.Fatal(err)
	}

	realPath := filepath.Join(root, "outside.qcow2")
	writeSnapshotTestFile(t, realPath, qcow2V3Fixture("../snapshots/"+id+"/vm-node.qcow2", "qcow2"))

	if err := os.MkdirAll(overlayDir, 0o700); err != nil {
		t.Fatal(err)
	}

	link := filepath.Join(overlayDir, "disk.qcow2")
	if err := os.Symlink(realPath, link); err != nil {
		t.Fatal(err)
	}

	scan := ScanPins(snapshotDir, []string{overlayDir}, map[string]bool{id: true})
	if len(scan.Pins) != 0 || len(scan.Dangling) != 0 || len(scan.Problems) != 1 {
		t.Fatalf("symlink overlay scanned: %+v", scan)
	}
}

func TestScanPinsMetadataDependenciesAndHostState(t *testing.T) {
	root := t.TempDir()
	clusterDir := filepath.Join(root, labLabel)
	snapshotDir := filepath.Join(clusterDir, "snapshots")
	overlayDir := filepath.Join(clusterDir, testKeyOverlay)
	agentState := filepath.Join(root, "agent-state")
	hostVMs := filepath.Join(agentState, "vms")
	id := fixtureSnapshotID
	absOverlay := filepath.Join(root, "absolute", "md-2.qcow2")

	writeMetadataForPins(t, snapshotDir, id, labLabel, map[string]any{
		testKeyDependencies: []map[string]any{
			{testKeyMachine: "md-1", testKeyOverlay: "overlay/md-1.qcow2", testKeySnapshot: id},
			{testKeyMachine: "md-2", testKeyOverlay: absOverlay, testKeySnapshot: id},
			{testKeyMachine: "md-3", testKeyOverlay: "overlay/md-3.qcow2", testKeySnapshot: testInvalidID},
		},
	})
	writeSnapshotTestFile(
		t,
		filepath.Join(hostVMs, "md-0-root.qcow2"),
		qcow2V2Fixture("../snapshots/"+id+"/vm-node.qcow2"),
	)

	scan := ScanPins(snapshotDir, []string{overlayDir, hostVMs}, map[string]bool{id: true})
	if len(scan.Problems) != 0 || len(scan.Dangling) != 0 {
		t.Fatalf("scan = %+v", scan)
	}

	if len(scan.Pins) != 3 {
		t.Fatalf("pins = %+v", scan.Pins)
	}

	overlays := map[string]bool{}

	for _, pin := range scan.Pins {
		if pin.Snapshot != id {
			t.Fatalf("unexpected pin %+v", pin)
		}

		overlays[pin.Overlay] = true
	}

	for _, want := range []string{
		filepath.Join(overlayDir, "md-1.qcow2"),
		absOverlay,
		filepath.Join(hostVMs, "md-0-root.qcow2"),
	} {
		if !overlays[want] {
			t.Fatalf("missing pin for %s from %+v", want, scan.Pins)
		}
	}
}

func writeMetadataForPins(t *testing.T, snapshotDir, id, cluster string, extra map[string]any) {
	t.Helper()

	metadata := map[string]any{
		testKeySchema:      2,
		testKeyID:          id,
		testKeyCluster:     cluster,
		testKeyKindCluster: "k8labs-mgmt",
		testKeyCreatedAt:   1,
		testKeyStatus:      statusComplete,
		testKeyToolVersion: testValueTest,
		testKeyPaths: map[string]string{
			etcdKey: testEtcdFile, testKeyKindConfig: testKindFile,
			testKeyCAPIState: testCAPIFile, journalName: testJournalFile,
		},
		etcdKey: map[string]any{
			fileKey: testEtcdFile, testKeyMember: "m", testKeyPeerURL: "p", testKeyEndpoint: "e",
			testKeyRevision: 1, testKeyKeys: 1, sizeKey: 1, testKeyServerVersion: "v",
		},
		fieldKind: map[string]any{
			nameKey: fieldKind, testKeyNode: testKeyNode, testKeyConfigFile: testKindFile, testKeyConfigSHA: "x",
		},
		testKeyFiles: []any{},
	}
	for key, value := range extra {
		metadata[key] = value
	}

	encoded, err := json.Marshal(metadata)
	if err != nil {
		t.Fatal(err)
	}

	writeSnapshotTestFile(t, filepath.Join(snapshotDir, id, "metadata.json"), encoded)
}

func TestScanPinsMissingDirectoriesAreEmpty(t *testing.T) {
	root := t.TempDir()

	scan := ScanPins(filepath.Join(root, "snapshots"), []string{filepath.Join(root, testKeyOverlay)}, nil)
	if len(scan.Pins) != 0 || len(scan.Dangling) != 0 || len(scan.Problems) != 0 {
		t.Fatalf("scan = %+v", scan)
	}
}
