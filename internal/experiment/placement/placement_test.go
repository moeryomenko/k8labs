package placement

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"
)

func fixtureForTest(t *testing.T) ([]byte, fixture) {
	t.Helper()

	b, e := os.ReadFile("../../../testdata/migration/reference/findings/placement.json")
	if e != nil {
		t.Fatal(e)
	}

	var f fixture
	if e = json.Unmarshal(b, &f); e != nil {
		t.Fatal(e)
	}

	return b, f
}

func fixtureState(t *testing.T) (map[string]string, []Pod) {
	t.Helper()
	_, f := fixtureForTest(t)

	c := map[string]string{}
	for _, p := range f.Capacity.Observed {
		c[p.Metadata.Name] = p.Metadata.UID
	}

	return c, f.Capacity.Observed
}

func TestP01StableCapacity(t *testing.T) {
	b, _ := fixtureForTest(t)

	r, e := Replay(context.Background(), b)
	if e != nil || r.Bound != 12 || r.Rejected != 3 || len(r.Latencies) != 12 || !r.Simulated {
		t.Fatalf("legacy returned zero rows; got %+v err=%v", r, e)
	}
}

func TestP02MissingUID(t *testing.T) {
	c, p := fixtureState(t)
	if _, e := Reduce(c, []string{"w1", "w2", "w3"}, [][]Pod{p, p[:14]}, 10*time.Second, true); e == nil {
		t.Fatal("missing UID accepted")
	}
}

func TestP03ReplacementUID(t *testing.T) {
	c, p := fixtureState(t)
	replaced := append([]Pod(nil), p...)

	replaced[0].Metadata.UID = "replacement"
	if _, e := Reduce(c, []string{"w1", "w2", "w3"}, [][]Pod{p, replaced}, 10*time.Second, true); e == nil {
		t.Fatal("replacement UID accepted")
	}
}

func TestP04TwoSecondsInMilliseconds(t *testing.T) {
	b, _ := fixtureForTest(t)

	r, e := Replay(context.Background(), b)
	if e != nil {
		t.Fatal(e)
	}

	for _, v := range r.Latencies {
		if v.Milliseconds != 2000 || v.Censored {
			t.Fatalf("%+v", v)
		}
	}
}

func TestP05EqualTimestampsCensored(t *testing.T) {
	c, p := fixtureState(t)
	p = append([]Pod(nil), p...)
	p[0].Metadata.Creation = p[0].Status.Conditions[0].Transition

	r, e := Reduce(c, []string{"w1", "w2", "w3"}, [][]Pod{p, p}, 10*time.Second, true)
	if e != nil || len(r.Latencies) == 0 || !r.Latencies[0].Censored || r.Latencies[0].Milliseconds != 0 {
		t.Fatalf("%+v %v", r, e)
	}
}

func TestSubResolutionLatencyCensored(t *testing.T) {
	c, pods := fixtureState(t)
	pods = append([]Pod(nil), pods...)
	pods[0].Metadata.Creation = pods[0].Status.Conditions[0].Transition.Add(-500 * time.Millisecond)

	result, err := Reduce(c, []string{"w1", "w2", "w3"}, [][]Pod{pods, pods}, 10*time.Second, true)
	if err != nil || len(result.Latencies) == 0 || !result.Latencies[0].Censored ||
		result.Latencies[0].Milliseconds != 500 {
		t.Fatalf("%+v %v", result, err)
	}
}

func TestP06EmptyTopologyDomain(t *testing.T) {
	if CheckTopology([]string{"a", "b", "c"}, map[string]int{"a": 2, "b": 2}, 1) == nil {
		t.Fatal("empty domain omitted")
	}
}

func TestP07TwoWorkersBlocked(t *testing.T) {
	c, p := fixtureState(t)
	if _, e := Reduce(c, []string{"w1", "w2"}, [][]Pod{p, p}, 10*time.Second, true); e == nil {
		t.Fatal("two-worker binding accepted")
	}
}

func TestP08WatchExpiryInvalidatesContinuity(t *testing.T) {
	c, p := fixtureState(t)

	events := []Observation{{At: 0, Pods: p}, {At: time.Second, Expired: true, Pods: p}}
	if _, e := Watch(c, []string{"w1", "w2", "w3"}, events, true); e == nil {
		t.Fatal("expired watch accepted")
	}
}

func TestP09ProfileDriftBlocked(t *testing.T) {
	if ValidateProfile("least-allocated", "most-allocated") == nil {
		t.Fatal("profile drift accepted")
	}
}

func TestP10UnexpectedRejection(t *testing.T) {
	c, p := fixtureState(t)
	p = append([]Pod(nil), p...)
	p[12].Status.Conditions = append(p[12].Status.Conditions[:0:0], p[12].Status.Conditions...)

	p[12].Status.Conditions[0].Reason = "AdmissionDenied"
	if _, e := Reduce(c, []string{"w1", "w2", "w3"}, [][]Pod{p, p}, 10*time.Second, true); e == nil {
		t.Fatal("unexpected rejection accepted")
	}

	_, p = fixtureState(t)

	p = append([]Pod(nil), p...)
	for i := 12; i < 15; i++ {
		p[i].Status.Conditions = append(p[i].Status.Conditions[:0:0], p[i].Status.Conditions...)
		p[i].Status.Conditions[0].Message = "0/3 nodes are available: 3 Insufficient cpu."
	}

	if _, e := Reduce(c, []string{"w1", "w2", "w3"}, [][]Pod{p, p}, 10*time.Second, true); e != nil {
		t.Fatal(e)
	}

	_, omitted := fixtureState(t)
	if _, e := Reduce(c, []string{"w1", "w2", "w3"}, [][]Pod{p, omitted}, 10*time.Second, true); e == nil {
		t.Fatal("missing reason mid-window accepted")
	}

	p[12].Status.Conditions[0].Message = "0/3 nodes are available: 2 Insufficient cpu, 1 node(s) had untolerated taint."
	if _, e := Reduce(c, []string{"w1", "w2", "w3"}, [][]Pod{p, p}, 10*time.Second, true); e == nil {
		t.Fatal("mixed causes accepted as capacity")
	}
}

func TestQualifiedControlPlaneRejectionIsExact(t *testing.T) {
	c, p := fixtureState(t)

	p = append([]Pod(nil), p...)
	for i := 12; i < 15; i++ {
		p[i].Status.Conditions = append(p[i].Status.Conditions[:0:0], p[i].Status.Conditions...)
		p[i].Status.Conditions[0].Message = "0/4 nodes are available: 3 Insufficient cpu, 1 node(s) didn't satisfy plugin(s) [NodeAffinity]. preemption: 0/4 nodes are available: 3 No preemption victims found"
	}

	events := []Observation{{At: 0, Pods: p}, {At: time.Second, Pods: p}}
	for i := 2; i <= 10; i++ {
		events = append(events, Observation{At: time.Duration(i) * time.Second, Pods: p})
	}

	if _, err := WatchWithControlPlane(c, []string{"w1", "w2", "w3"}, events, true); err != nil {
		t.Fatal(err)
	}

	for _, bad := range []string{"0/4 nodes are available: 3 Insufficient cpu, 1 node(s) had untolerated taint(s), 1 node(s) had untolerated taint(s).", "0/4 nodes are available: 3 Insufficient cpu, 1 node(s) had volume conflict.", "0/4 nodes are available: 2 Insufficient cpu, 1 node(s) had untolerated taint(s)."} {
		changed := append([]Pod(nil), p...)
		changed[12].Status.Conditions = append(changed[12].Status.Conditions[:0:0], changed[12].Status.Conditions...)
		changed[12].Status.Conditions[0].Message = bad

		altered := append([]Observation(nil), events...)

		altered[len(altered)-1].Pods = changed
		if _, err := WatchWithControlPlane(c, []string{"w1", "w2", "w3"}, altered, true); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}

func TestReplayRejectsIncorrectCapacityAndCounts(t *testing.T) {
	b, _ := fixtureForTest(t)

	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}

	workers := doc["workers"].([]any)
	alloc := workers[0].(map[string]any)["status"].(map[string]any)["allocatable"].(map[string]any)
	alloc["cpu"] = "4"

	changed, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}

	if _, err = Replay(context.Background(), changed); err == nil {
		t.Fatal("wrong capacity accepted")
	}

	if err = json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}

	capacity := doc["capacity"].(map[string]any)
	submitted := capacity["submitted"].([]any)
	observed := capacity["observed"].([]any)
	capacity["submitted"] = submitted[:14]
	capacity["observed"] = observed[:14]

	changed, err = json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}

	if _, err = Replay(context.Background(), changed); err == nil {
		t.Fatal("incomplete burst accepted")
	}
}
