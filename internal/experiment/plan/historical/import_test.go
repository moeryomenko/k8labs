package historical

import (
	"bytes"
	"os"
	"testing"
)

func TestHistoricalOrders(t *testing.T) {
	for _, family := range []string{"kube-sched", "linux-sched", "sched-core-modes", "sched-core-delta", "sched-core-delta-steal", "cpu-limits", "cpu-limits-phase8"} {
		t.Run(family, func(t *testing.T) {
			b, e := os.ReadFile("../../../../testdata/migration/reference/plans/" + family + ".json")
			if e != nil {
				t.Fatal(e)
			}

			got, e := Read(family, b)
			if e != nil {
				t.Fatal(e)
			}

			if got.Executable || !bytes.Equal(got.Original, b) || len(got.SHA256) != 64 {
				t.Fatal("bad provenance")
			}
		})
	}
}
