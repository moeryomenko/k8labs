package pilot

import (
	"strings"
	"testing"

	"github.com/moeryomenko/k8labs/internal/experiment/plan/phase8"
)

func TestBracketOutcomes(t *testing.T) {
	trials := []phase8.Trial{
		{LimitMillicores: 50, Outcome: phase8.Invalid},
		{LimitMillicores: 100, Outcome: phase8.BreachesSLO},
		{LimitMillicores: 200, Outcome: phase8.MeetsSLO},
	}

	got, err := EvaluateTrials(trials, 200)
	if err != nil || got.PassingMillicores != 200 || got.FailingBelowMillicores == nil ||
		*got.FailingBelowMillicores != 100 ||
		got.Stop != "capacity-reached" {
		t.Fatalf("%+v %v", got, err)
	}

	for _, tc := range []struct {
		trials []phase8.Trial
		want   string
	}{
		{nil, "no trials"},
		{[]phase8.Trial{{LimitMillicores: 1, Outcome: phase8.Invalid}}, "every trial was invalid"},
		{[]phase8.Trial{{LimitMillicores: 1, Outcome: phase8.BreachesSLO}}, "unsatisfiable"},
		{[]phase8.Trial{{LimitMillicores: 1, Outcome: phase8.Invalid}, {LimitMillicores: 1, Outcome: phase8.MeetsSLO}}, "strictly increase"},
		{[]phase8.Trial{{LimitMillicores: 201, Outcome: phase8.MeetsSLO}}, "exceeds node capacity"},
	} {
		_, err := EvaluateTrials(tc.trials, 200)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%v: %v", tc.trials, err)
		}
	}
}
