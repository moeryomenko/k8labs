package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moeryomenko/k8labs/internal/experiment/evidence"
	"github.com/moeryomenko/k8labs/internal/experiment/freeze"
	"github.com/moeryomenko/k8labs/internal/experiment/plan"
)

func TestS06CPUFreezeValidationCLI(t *testing.T) {
	dir := t.TempDir()

	policies := freeze.CPUPolicies{Protocol: "cpu-limits-v1", Status: "PASS"}
	for _, name := range []string{"cpu-bound", "io-bound", "memory-bound", "hybrid"} {
		policies.Policies = append(
			policies.Policies,
			freeze.CPUPolicy{
				Workload:      name,
				FitMillicores: 1000,
				LowMillicores: 500,
				Status:        "PASS",
				Evidence:      []json.RawMessage{json.RawMessage(`{"observed":true}`)},
			},
		)
	}

	_, rendered, err := freeze.RenderCPULimits(policies)
	if err != nil {
		t.Fatal(err)
	}

	write := func(name string, value any) string {
		t.Helper()

		path := filepath.Join(dir, name)

		data, e := json.Marshal(value)
		if e != nil {
			t.Fatal(e)
		}

		if e = os.WriteFile(path, data, 0o600); e != nil {
			t.Fatal(e)
		}

		return path
	}
	policyPath := write("policy.json", policies)
	renderedPath := write("rendered.json", rendered)
	sizePath := "../../testdata/migration/reference/synthetic/cpu-limits/sample-size.json"
	invoke := func() (string, error) {
		var out bytes.Buffer

		c := New(&out, &bytes.Buffer{})
		c.SetArgs(
			[]string{
				commandExperiment,
				"validate-cpu-freeze",
				"--cpu-policies",
				policyPath,
				"--sample-size",
				sizePath,
				"--rendered",
				renderedPath,
			},
		)
		err := c.Execute()

		return out.String(), err
	}

	out, err := invoke()
	if err != nil || !strings.Contains(out, `"valid":true`) || !strings.Contains(out, `"synthetic":true`) {
		t.Fatalf("valid freeze: %s %v", out, err)
	}

	rendered["cpu-bound"] = freeze.CPUValues{FitMillicores: 900, LowMillicores: 500}
	write("rendered.json", rendered)

	if _, err = invoke(); err == nil {
		t.Fatal("altered renderer accepted")
	}

	rendered["cpu-bound"] = freeze.CPUValues{FitMillicores: 1000, LowMillicores: 500}
	write("rendered.json", rendered)
	sizePath = write("empty.json", map[string]any{})

	if _, err = invoke(); err == nil {
		t.Fatal("empty sample size accepted")
	}

	policies.Status = "FAIL"
	write("policy.json", policies)

	if _, err = invoke(); err == nil {
		t.Fatal("failed policy accepted")
	}
}

func TestS01QuotaDesignAndObserverStatusesCLI(t *testing.T) {
	dir := t.TempDir()
	previewPath, sizePath, designPath, statusPath := filepath.Join(
		dir,
		"preview.json",
	), filepath.Join(
		dir,
		"size.json",
	), filepath.Join(
		dir,
		"design.json",
	), filepath.Join(
		dir,
		"statuses.json",
	)
	invoke := func(args ...string) error {
		c := New(&bytes.Buffer{}, &bytes.Buffer{})
		c.SetArgs(args)

		return c.Execute()
	}
	write := func(path string, value any) {
		t.Helper()

		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}

		if err = os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if err := invoke(commandExperiment, planCommand, "linux-sched/quota-v3/http", phaseFlag, "preview", seedFlag, "42", outFlag, previewPath); err != nil {
		t.Fatal(err)
	}

	write(sizePath, freeze.SampleSize{SchemaVersion: 1, Workload: "http", Blocks: 24, Provenance: "approved-sizing"})

	if err := invoke(commandExperiment, "quota-design", planFlag, previewPath, "--sample-size", sizePath, outFlag, designPath); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(designPath)
	if err != nil {
		t.Fatal(err)
	}

	var q quotaDesign
	if err = json.Unmarshal(data, &q); err != nil {
		t.Fatal(err)
	}

	if len(q.Design.Blocks) != 24 || q.SampleSize.Blocks != 24 {
		t.Fatal("frozen N not applied")
	}

	statuses := make([]plan.QuotaCellStatus, 0, len(q.Design.Blocks[0].OrderedCells))
	for _, cell := range q.Design.Blocks[0].OrderedCells {
		s := plan.QuotaCellStatus{CellID: cell.ID, ObserverDirectory: cell.ObserverDirectory}

		for _, observer := range q.Design.Protocol.Observers {
			if observer.Required {
				s.Observers = append(s.Observers, evidence.ObserverStatus{Name: observer.Name, Complete: true})
			}
		}

		statuses = append(statuses, s)
	}

	write(statusPath, statuses)

	check := func() error {
		return invoke(
			commandExperiment,
			"validate-quota-block",
			"--design",
			designPath,
			"--block",
			"b001",
			"--statuses",
			statusPath,
		)
	}
	if err = check(); err != nil {
		t.Fatal(err)
	}

	completeStatuses, err := os.ReadFile(statusPath)
	if err != nil {
		t.Fatal(err)
	}

	for _, field := range [][]byte{nil, []byte(`,"lost_events":null`)} {
		incomplete := bytes.Replace(completeStatuses, []byte(`,"lost_events":0`), field, 1)
		if err := os.WriteFile(statusPath, incomplete, 0o600); err != nil {
			t.Fatal(err)
		}

		if err := check(); err == nil || !strings.Contains(err.Error(), "missing explicit observer lost_events") {
			t.Fatalf("implicit observer event count accepted: %v", err)
		}
	}

	for _, malformed := range []struct{ field, diagnostic string }{
		{`,"lost_events":1,"lost_events":0`, "duplicate"},
		{`,"lost_events":1,"Lost_Events":0`, "noncanonical"},
	} {
		raw := bytes.Replace(completeStatuses, []byte(`,"lost_events":0`), []byte(malformed.field), 1)
		if err := os.WriteFile(statusPath, raw, 0o600); err != nil {
			t.Fatal(err)
		}

		if err := check(); err == nil || !strings.Contains(err.Error(), malformed.diagnostic) {
			t.Fatalf("ambiguous observer count accepted: %v", err)
		}
	}

	statuses[0].Observers[0].LostEvents = 1
	write(statusPath, statuses)

	if err = check(); err == nil {
		t.Fatal("lost observer events accepted")
	}

	statuses[0].Observers[0].LostEvents = 0
	statuses[0].ObserverDirectory = statuses[1].ObserverDirectory
	write(statusPath, statuses)

	if err = check(); err == nil {
		t.Fatal("shared observer directory accepted")
	}

	statuses[0].ObserverDirectory = q.Design.Blocks[0].OrderedCells[0].ObserverDirectory
	write(statusPath, statuses)

	quotas := freeze.Quotas{SchemaVersion: 1, Kind: "frozen-cpu-quotas", ControlScheduler: "eevdf"}
	for _, workload := range []string{"http", "ffmpeg", "postgres", "stress-ng", "mixed-http-ffmpeg"} {
		quotas.Quotas = append(quotas.Quotas, freeze.Quota{Workload: workload, CPULimit: "500m", ObservedRatio: 0.2})
	}

	quotaPath, bandwidthPath := filepath.Join(dir, "quota.json"), filepath.Join(dir, "bandwidth.json")
	write(quotaPath, quotas)

	yes, no := true, false
	quotaUS, periodUS := int64(50000), int64(100000)
	bandwidth := []freeze.BandwidthEvidence{
		{
			Scheduler:      "scx_lavd",
			ProbeSupported: &yes,
			FlagEnabled:    &yes,
			QuotaUS:        &quotaUS,
			PeriodUS:       &periodUS,
			Source:         "recorded-cgroup",
		},
		{
			Scheduler:      "scx_mavd",
			ProbeSupported: &yes,
			FlagEnabled:    &yes,
			QuotaUS:        &quotaUS,
			PeriodUS:       &periodUS,
			Source:         "recorded-cgroup",
		},
	}
	write(bandwidthPath, bandwidth)

	admit := func(out string) error {
		return invoke(
			commandExperiment,
			"admit-quota-block",
			"--design",
			designPath,
			"--block",
			"b001",
			"--statuses",
			statusPath,
			"--quota",
			quotaPath,
			"--bandwidth",
			bandwidthPath,
			outFlag,
			filepath.Join(dir, out),
		)
	}
	if err = admit("valid.json"); err != nil {
		t.Fatalf("valid offline admission: %v", err)
	}

	bandwidth[1].ProbeSupported = &no
	write(bandwidthPath, bandwidth)

	if err = admit("bad-bandwidth.json"); err == nil {
		t.Fatal("unsupported mavd bandwidth accepted")
	}

	bad, err := os.ReadFile(filepath.Join(dir, "bad-bandwidth.json"))
	if err != nil || !bytes.Contains(bad, []byte(`"valid": false`)) {
		t.Fatal("failed bandwidth diagnostics not persisted")
	}

	bandwidth[1].ProbeSupported = &yes
	write(bandwidthPath, bandwidth)

	statuses[0].Observers[0].LostEvents = 1
	write(statusPath, statuses)

	if err = admit("bad-observer.json"); err == nil {
		t.Fatal("lost observer accepted")
	}

	bad, err = os.ReadFile(filepath.Join(dir, "bad-observer.json"))
	if err != nil || !bytes.Contains(bad, []byte(`"lost_events": 1`)) {
		t.Fatal("observer diagnostic not persisted")
	}

	statuses[0].Observers[0].LostEvents = 0

	statusJSON, err := json.Marshal(statuses)
	if err != nil {
		t.Fatal(err)
	}

	var statusObjects []map[string]any
	if err = json.Unmarshal(statusJSON, &statusObjects); err != nil {
		t.Fatal(err)
	}

	observers := statusObjects[0]["observers"].([]any)
	delete(observers[0].(map[string]any), "lost_events")
	write(statusPath, statusObjects)

	if err = admit("missing-observer.json"); err == nil {
		t.Fatal("missing loss counter accepted")
	}

	write(statusPath, statuses)

	bandwidth[0].FlagEnabled = nil
	write(bandwidthPath, bandwidth)

	if err = admit("missing-flag.json"); err == nil {
		t.Fatal("missing bandwidth flag accepted")
	}
}
