package plan

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

func TestPlacementGolden(t *testing.T) {
	lock, e := os.ReadFile("../../../tests/cli-fixtures/versions.lock.yaml")
	if e != nil {
		t.Fatal(e)
	}

	b, e := Compile("kube-sched/capacity", "smoke", 20261015, lock)
	if e != nil {
		t.Fatal(e)
	}

	g, e := os.ReadFile("../../../testdata/migration/proposed/placement-design.json")
	if e != nil {
		t.Fatal(e)
	}

	var got, want any
	if e = json.Unmarshal(b, &got); e != nil {
		t.Fatal(e)
	}

	if e = json.Unmarshal(g, &want); e != nil {
		t.Fatal(e)
	}

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("design differs from golden:\n%s", b)
	}
}

func TestFiveFamilyPreviews(t *testing.T) {
	lock, err := os.ReadFile("../../../versions.lock.yaml")
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		id, phase string
		cells     int
	}{{"kube-sched/capacity", "smoke", 2}, {"sched-core-modes/matrix", modePreview, 20}, {"sched-core-delta/kernel", modePreview, 10}, {"linux-sched/quota-v3/http", modePreview, 12}, {"cpu-limits/design", modePreview, 36}}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			b, err := Compile(tc.id, tc.phase, 123, lock)
			if err != nil {
				t.Fatal(err)
			}

			var d struct {
				Executable bool     `json:"executable"`
				Claims     []string `json:"claims"`
				Cost       *struct {
					Cells      int    `json:"cells"`
					DurationMS *int64 `json:"duration_ms"`
				} `json:"cost"`
				Blocks []struct {
					OrderedCells []json.RawMessage `json:"ordered_cells"`
					Cells        []json.RawMessage `json:"cells"`
				} `json:"blocks"`
			}
			if err = json.Unmarshal(b, &d); err != nil {
				t.Fatal(err)
			}

			if len(d.Claims) == 0 ||
				(tc.phase == modePreview && (d.Cost == nil || d.Cost.Cells < tc.cells || d.Cost.DurationMS != nil)) {
				t.Fatal("missing claims or unresolved cost")
			}

			if len(d.Blocks) == 0 {
				t.Fatal("wrong block count")
			}

			n := len(d.Blocks[0].OrderedCells) + len(d.Blocks[0].Cells)
			if n != tc.cells || d.Executable {
				t.Fatalf("cells=%d executable=%t", n, d.Executable)
			}
		})
	}
}
