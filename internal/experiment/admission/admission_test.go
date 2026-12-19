package admission

import "testing"

func TestS02QuotaCapabilityBlocksFallback(t *testing.T) {
	if CheckBandwidth("scx_lavd", "limited", false, false) == nil {
		t.Fatal("unsupported quota accepted")
	}

	if e := CheckBandwidth("scx_lavd", "limited", true, true); e != nil {
		t.Fatal(e)
	}
}

func TestS03RequiredObserverLossInvalid(t *testing.T) {
	if CheckObservers([]Observer{{Name: "trace", Required: true, Complete: true, LostEvents: 1}}) == nil {
		t.Fatal("loss accepted")
	}
}

func TestS04BaselineTasksMustReadBack(t *testing.T) {
	if CheckRestore(map[string]string{"cgroup_mode": "tasks"}, map[string]string{"cgroup_mode": "max"}) == nil {
		t.Fatal("wrong mode accepted")
	}
}

func TestS05ChangedHostStateBlocks(t *testing.T) {
	if CheckRestore(
		map[string]string{"affinity": "0-3", "governor": "performance"},
		map[string]string{"affinity": "0-3", "governor": "powersave"},
	) == nil {
		t.Fatal("changed governor accepted")
	}
}
