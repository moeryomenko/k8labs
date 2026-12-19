package binding

import (
	"bytes"
	"strings"
	"testing"
)

func TestFreezeDeterminismAndDrift(t *testing.T) {
	hash := strings.Repeat("a", 64)
	b := Binding{
		Format:       "k8labs.binding/v1",
		DesignDigest: hash,
		ClusterUID:   "cluster",
		Workers: []Worker{
			{Name: "w2", UID: "2", BootID: "boot2", Kernel: "k", CPUSet: "0"},
			{Name: "w1", UID: "1", BootID: "boot1", Kernel: "k", CPUSet: "0"},
		},
		Images:         map[string]string{"image": hash},
		Tools:          map[string]string{"tool": hash},
		ClockSource:    "pod",
		ClockPrecision: "1s",
	}

	raw, d, e := Freeze(b)
	if e != nil {
		t.Fatal(e)
	}

	b.Workers[0], b.Workers[1] = b.Workers[1], b.Workers[0]

	raw2, d2, e := Freeze(b)
	if e != nil || !bytes.Equal(raw, raw2) || d != d2 {
		t.Fatal("unstable binding", e)
	}

	other := b
	other.Workers = append([]Worker(nil), b.Workers...)

	other.Workers[0].BootID = "different"
	if Check(b, other) == nil {
		t.Fatal("boot drift accepted")
	}
}
