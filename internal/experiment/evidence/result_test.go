package evidence

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/experiment/placement"
)

func TestPlacementTimingAndFixtureIdentity(t *testing.T) {
	fixture, err := os.ReadFile("../../../testdata/migration/reference/findings/placement.json")
	if err != nil {
		t.Fatal(err)
	}

	result, err := placement.Replay(context.Background(), fixture)
	if err != nil {
		t.Fatal(err)
	}

	check := func(r placement.Result) error {
		data, e := json.Marshal(r)
		if e != nil {
			t.Fatal(e)
		}

		return ValidatePlacementForFixture(data, fixture)
	}
	if err = check(result); err != nil {
		t.Fatal(err)
	}

	subresolution := result
	subresolution.Latencies = append([]placement.Latency(nil), result.Latencies...)
	subresolution.Latencies[0].Scheduled = subresolution.Latencies[0].Created.Add(500 * time.Millisecond)
	subresolution.Latencies[0].Milliseconds = 500

	subresolution.Latencies[0].Censored = true
	if err = check(subresolution); err != nil {
		t.Fatalf("sub-resolution value: %v", err)
	}

	subresolution.Latencies[0].Censored = false
	if err = check(subresolution); err == nil {
		t.Fatal("uncensored sub-resolution value accepted")
	}

	for _, mutate := range []func(*placement.Latency){
		func(l *placement.Latency) { l.Milliseconds++ },
		func(l *placement.Latency) { l.Source = "unknown" },
		func(l *placement.Latency) { l.Precision = "1ms" },
		func(l *placement.Latency) { l.Censored = !l.Censored },
		func(l *placement.Latency) { l.UID = "foreign" },
		func(l *placement.Latency) { l.Created = l.Created.Add(-time.Second); l.Milliseconds += 1000 },
	} {
		copyResult := result
		copyResult.Latencies = append([]placement.Latency(nil), result.Latencies...)
		mutate(&copyResult.Latencies[0])

		if err = check(copyResult); err == nil {
			t.Fatal("altered latency accepted")
		}
	}
}
