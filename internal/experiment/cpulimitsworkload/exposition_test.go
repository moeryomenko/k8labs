package cpulimitsworkload

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/experiment/cpuobserver"
)

func fixtureExposition() string {
	labels := `{cell_id="cell",pod_uid="uid",node="node",namespace="ns",pod="pod",container="app",level="container_scope",qos="Burstable"}`

	var b strings.Builder

	for name, typ := range requiredMetricsDefinition() {
		kind := "counter"
		if typ.String() == "GAUGE" {
			kind = "gauge"
		}

		fmt.Fprintf(&b, "# TYPE %s %s\n%s%s 1\n", name, kind, name, labels)
	}

	return b.String()
}

func TestObserverExpositionRoundTrip(t *testing.T) {
	root := t.TempDir()

	dir := filepath.Join(root, valuePod, "scope")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	files := map[string]string{
		"cpu.stat":       "usage_usec 1500000\nnr_periods 12\nnr_throttled 3\nthrottled_usec 250000\n",
		"cpu.weight":     "200\n",
		"cpu.max":        "50000 100000\n",
		"memory.current": "1024\n",
		"memory.stat":    "inactive_file 24\n",
		"cpu.pressure":   "some total=2500000\n",
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	target := cpuobserver.Target{
		UID:       uidKey,
		Namespace: "ns",
		Pod:       valuePod,
		Container: appLabel,
		QoS:       burstableLabel,
		Level:     fieldContainerScope,
		CellID:    fieldCell,
		Path:      "pod/scope",
	}

	text, err := cpuobserver.Render(root, []cpuobserver.Target{target}, nodeLabel)
	if err != nil {
		t.Fatal(err)
	}

	id := MetricIdentity{
		CellID:    fieldCell,
		PodUID:    uidKey,
		Node:      nodeLabel,
		Namespace: "ns",
		Pod:       valuePod,
		Container: appLabel,
		Level:     fieldContainerScope,
		QoS:       burstableLabel,
	}

	rows, err := ParseExposition([]byte(text), id, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	if len(rows) != 10 {
		t.Fatalf("got %d rows", len(rows))
	}
}

func TestParseExpositionBindsExactIdentity(t *testing.T) {
	id := MetricIdentity{
		CellID:    fieldCell,
		PodUID:    uidKey,
		Node:      nodeLabel,
		Namespace: "ns",
		Pod:       valuePod,
		Container: appLabel,
		Level:     fieldContainerScope,
		QoS:       burstableLabel,
	}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	text := fixtureExposition()

	rows, err := ParseExposition([]byte(text), id, now)
	if err != nil {
		t.Fatal(err)
	}

	if len(rows) != 6 {
		t.Fatalf("got %d rows", len(rows))
	}

	for _, r := range rows {
		if r.Timestamp != "2026-01-01T00:00:00Z" || r.Source != "collector" {
			t.Fatalf("bad row %+v", r)
		}
	}

	id.PodUID = "replacement"
	if _, err = ParseExposition([]byte(text), id, now); err == nil {
		t.Fatal("wrong UID accepted")
	}
}

func TestParseExpositionRejectsMissingAmbiguousAndNonfinite(t *testing.T) {
	id := MetricIdentity{
		CellID:    fieldCell,
		PodUID:    uidKey,
		Node:      nodeLabel,
		Namespace: "ns",
		Pod:       valuePod,
		Container: appLabel,
		Level:     fieldContainerScope,
		QoS:       burstableLabel,
	}
	now := time.Now()
	text := fixtureExposition()

	labels := `{cell_id="cell",pod_uid="uid",node="node",namespace="ns",pod="pod",container="app",level="container_scope",qos="Burstable"}`
	for _, raw := range []string{strings.Replace(text, "container_cpu_usage_seconds_total"+labels+" 1\n", "", 1), text + "container_cpu_usage_seconds_total" + labels + " 2\n", strings.Replace(text, "container_cpu_usage_seconds_total"+labels+" 1\n", "container_cpu_usage_seconds_total"+labels+" NaN\n", 1)} {
		if _, err := ParseExposition([]byte(raw), id, now); err == nil {
			t.Fatal("invalid exposition accepted")
		}
	}
}
