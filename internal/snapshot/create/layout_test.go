package create

import (
	"strings"
	"testing"
	"time"
)

func TestFormatTimestampProducesSortableUTCIDs(t *testing.T) {
	cases := []struct {
		seconds uint64
		want    string
	}{
		{1767325445, "2026-01-02T03-44-05Z"},
		{1767325446, "2026-01-02T03-44-06Z"},
		{1709164800, "2024-02-29T00-00-00Z"},
		{0, "1970-01-01T00-00-00Z"},
	}

	for _, tc := range cases {
		got, err := FormatTimestamp(tc.seconds)
		if err != nil || got != tc.want {
			t.Errorf("FormatTimestamp(%d) = %q, %v, want %q", tc.seconds, got, err, tc.want)
		}
	}
}

func TestSnapshotIDValidation(t *testing.T) {
	for _, valid := range []string{testID, "2025-12-31T23-59-59Z", "2024-02-29T00-00-00Z"} {
		if !IsSnapshotID(valid) {
			t.Errorf("IsSnapshotID(%q) = false", valid)
		}
	}

	for _, invalid := range []string{
		"",
		"not-an-id",
		"2026-01-02-03-04-05Z",
		"2026-13-02T03-04-05Z",
		"2026-00-02T03-04-05Z",
		"2026-01-00T03-04-05Z",
		"2026-01-02T03:04:05Z",
		"2026-01-02T03-04-05",
		"2024-02-30T00-00-00Z",
		"../escape",
	} {
		if IsSnapshotID(invalid) {
			t.Errorf("IsSnapshotID(%q) = true", invalid)
		}
	}
}

func TestRequestResolveDerivesIDAndRejectsInvalidID(t *testing.T) {
	request := SnapshotRequest{
		Cluster:     testCluster,
		KindCluster: testKindCluster,
		KindConfig:  "/tmp/kind.yaml",
		HostState:   "/tmp/state",
		Now:         1767325445,
	}

	inputs, err := request.Resolve()
	if err != nil {
		t.Fatal(err)
	}

	if inputs.SnapshotID != "2026-01-02T03-44-05Z" {
		t.Fatalf("derived snapshot id = %q", inputs.SnapshotID)
	}

	request = request.WithSnapshotID("../escape")
	if _, err = request.Resolve(); err == nil || !strings.Contains(err.Error(), "not a snapshot id") {
		t.Fatalf("invalid id error = %v", err)
	}

	request = NewSnapshotRequest(testCluster, testKindCluster, "/tmp/kind.yaml", "/tmp/state").
		WithMachines(testMachineCP, testMachineWorker)
	if len(request.Machines) != 2 || request.ToolVersion == "" {
		t.Fatalf("request = %+v", request)
	}

	original := request.WithSnapshotID(testID)
	inputs = resolveTestInputs(t, original)
	inputs.Machines[0] = "changed"

	resolved, err := ResolveInputs(original)
	if err != nil {
		t.Fatal(err)
	}

	if resolved.Machines[0] != testMachineCP {
		t.Fatalf("Resolve did not copy machines: %v", resolved.Machines)
	}

	if _, err = CurrentTimestampID(); err != nil {
		t.Fatal(err)
	}

	tools := NewSnapshotTools(testPodman, testKubectl, testKind, testContextName).WithTimeout(3 * time.Second)
	if tools.Timeout != 3*time.Second {
		t.Fatalf("timeout = %v", tools.Timeout)
	}
}

func TestSnapshotLayoutShapeAndEnsure(t *testing.T) {
	root := t.TempDir()
	layout := NewSnapshotLayout(root, testCluster)

	if err := layout.Ensure(); err != nil {
		t.Fatal(err)
	}

	if got := layout.ClusterDir(); got != root+"/"+testCluster {
		t.Fatalf("ClusterDir = %q", got)
	}

	if got := layout.SnapshotsDir(); got != root+"/"+testCluster+"/"+SnapshotsDir {
		t.Fatalf("SnapshotsDir = %q", got)
	}

	if got := layout.StagingDir(); got != root+"/"+testCluster+"/"+StagingDir {
		t.Fatalf("StagingDir = %q", got)
	}

	if got := layout.CurrentLink(); got != root+"/"+testCluster+"/"+CurrentLink {
		t.Fatalf("CurrentLink = %q", got)
	}

	if got := layout.OverlayDir(); got != root+"/"+testCluster+"/"+OverlayDir {
		t.Fatalf("OverlayDir = %q", got)
	}

	if got := layout.SnapshotDir(testID); got != layout.SnapshotsDir()+"/"+testID {
		t.Fatalf("SnapshotDir = %q", got)
	}

	staging := NewStagingArea(layout, testID)
	if staging.Path(EtcdFile) != layout.StagingSnapshotDir(testID)+"/"+EtcdFile {
		t.Fatalf("StagingArea.Path = %q", staging.Path(EtcdFile))
	}

	if err := NewSnapshotLayout(root, "../escape").Ensure(); err == nil {
		t.Fatal("invalid cluster accepted")
	}
}
