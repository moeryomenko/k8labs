package evidence

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/moeryomenko/k8labs/experiment/dsl"
)

func TestS03RequiredEvidenceRejectsLossAndBadChecksums(t *testing.T) {
	p := dsl.Protocol{
		Observers:        []dsl.Observer{{Name: traceLabel, Required: true}},
		RequiredEvidence: []dsl.EvidenceRequirement{{Name: "trace.jsonl", Observer: traceLabel}},
	}
	payload := []byte("sample\n")
	h := sha256.Sum256(payload)
	artifact := Artifact{Name: "trace.jsonl", Observer: traceLabel, SHA256: hex.EncodeToString(h[:]), Data: payload}
	good := make([]ObserverStatus, 1, 2)

	good[0] = ObserverStatus{Name: traceLabel, Complete: true}
	if e := ValidateRequired(p, good, []Artifact{artifact}); e != nil {
		t.Fatal(e)
	}

	if ValidateRequired(
		p,
		[]ObserverStatus{{Name: traceLabel, Complete: true, LostEvents: 1}},
		[]Artifact{artifact},
	) == nil {
		t.Fatal("observer loss accepted")
	}

	wrongObserver := artifact

	wrongObserver.Observer = "other"
	if ValidateRequired(p, append(good, ObserverStatus{Name: "other", Complete: true}), []Artifact{wrongObserver}) == nil {
		t.Fatal("wrong artifact observer accepted")
	}

	artifact.Data = []byte("changed")
	if ValidateRequired(p, good, []Artifact{artifact}) == nil {
		t.Fatal("checksum mismatch accepted")
	}

	if ValidateRequired(p, good, nil) == nil {
		t.Fatal("missing artifact accepted")
	}
}
