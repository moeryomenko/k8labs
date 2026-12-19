package cpulimits

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

func TestCellsMatchHistoricalFixture(t *testing.T) {
	b, e := os.ReadFile("../../../../testdata/migration/reference/plans/cpu-limits.json")
	if e != nil {
		t.Fatal(e)
	}

	var fixture struct {
		Blocks []struct {
			Cells []Cell `json:"cells"`
		} `json:"blocks"`
	}
	if e = json.Unmarshal(b, &fixture); e != nil {
		t.Fatal(e)
	}

	want := map[string]Cell{}
	for _, c := range fixture.Blocks[0].Cells {
		want[c.ID] = c
	}

	got := Cells()
	if len(got) != 36 || len(want) != 36 {
		t.Fatal("wrong count")
	}

	for _, c := range got {
		if !reflect.DeepEqual(c, want[c.ID]) {
			t.Fatalf("cell %s differs: %+v vs %+v", c.ID, c, want[c.ID])
		}
	}

	a, e := Schedule(2, 17)
	if e != nil {
		t.Fatal(e)
	}

	z, e := Schedule(2, 17)
	if e != nil || !reflect.DeepEqual(a, z) {
		t.Fatal("unstable order", e)
	}
}
