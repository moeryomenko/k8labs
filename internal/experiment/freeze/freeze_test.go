package freeze

import (
	"encoding/json"
	"testing"
)

func TestQuotaAndSampleFreeze(t *testing.T) {
	q := Quotas{SchemaVersion: 1, Kind: "frozen-cpu-quotas", ControlScheduler: "eevdf"}
	for _, w := range []string{"http", "ffmpeg", "postgres", "stress-ng", "mixed-http-ffmpeg"} {
		q.Quotas = append(q.Quotas, Quota{Workload: w, CPULimit: "500m", ObservedRatio: 0.2})
	}

	if e := ValidateQuota(q); e != nil {
		t.Fatal(e)
	}

	q.Quotas[0].ObservedRatio = 0.01
	if ValidateQuota(q) == nil {
		t.Fatal("low throttling accepted")
	}

	if ValidateSampleSize(SampleSize{SchemaVersion: 1, Workload: "http", Blocks: 13, Provenance: "pilot"}) == nil {
		t.Fatal("unbalanced count accepted")
	}

	if ValidateReadback("500m", "500m", "1") == nil {
		t.Fatal("readback mismatch accepted")
	}
}

func TestCPUPolicyRenderAdmissionAndReadback(t *testing.T) {
	p := CPUPolicies{Protocol: cpuLimitsV1Label, Status: statusPASS}
	for _, name := range []string{workloadCpuBound, valueIoBound, valueMemoryBound, modeHybrid} {
		p.Policies = append(
			p.Policies,
			CPUPolicy{
				Workload:      name,
				FitMillicores: 1000,
				LowMillicores: 500,
				Status:        statusPASS,
				Evidence:      []json.RawMessage{json.RawMessage(`{"ok":true}`)},
			},
		)
	}

	admitted, rendered, err := RenderCPULimits(p)
	if err != nil {
		t.Fatal(err)
	}

	readback := append([]CPUReadback(nil), admitted...)
	equivalent := "1"

	readback[0].Limit = &equivalent
	if err = ValidateCPUAdmission(p, rendered, admitted, readback); err != nil {
		t.Fatal(err)
	}

	zero := "0"

	readback[2].Limit = &zero
	if ValidateCPUAdmission(p, rendered, admitted, readback) == nil {
		t.Fatal("zero accepted as absent")
	}

	readback[2].Limit = nil

	readback[1].Limit = nil
	if ValidateCPUAdmission(p, rendered, admitted, readback) == nil {
		t.Fatal("missing limited readback accepted")
	}

	if ValidateCPUAdmission(p, rendered, admitted, admitted[:len(admitted)-1]) == nil {
		t.Fatal("incomplete readback accepted")
	}

	p.Status = statusFAIL
	if _, _, err = RenderCPULimits(p); err == nil {
		t.Fatal("failed policy rendered")
	}
}

func TestS06FailedCPUFreezeBlocks(t *testing.T) {
	if ValidateCPUPolicies(CPUPolicies{Protocol: cpuLimitsV1Label, Status: statusFAIL}, nil) == nil {
		t.Fatal("failed freeze accepted")
	}

	if ValidateSampleSize(SampleSize{}) == nil {
		t.Fatal("empty sample freeze accepted")
	}
}
