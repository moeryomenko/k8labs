package host

import (
	"context"
	"reflect"
	"testing"

	"github.com/moeryomenko/k8labs/internal/execx"
)

func TestInspectAgentReadOnly(t *testing.T) {
	runner := func(_ context.Context, r execx.Request) (execx.Result, error) {
		want := []string{"--user", "show", "--property=LoadState,ActiveState,SubState", "--", HostAgentService}
		if !reflect.DeepEqual(r.Args, want) {
			t.Fatalf("unexpected argv %v", r.Args)
		}

		return execx.Result{Stdout: []byte("LoadState=loaded\nActiveState=active\nSubState=running\n")}, nil
	}

	state, err := InspectAgent(context.Background(), runner, "/usr/bin/systemctl", nil)
	if err != nil || state.ActiveState != statusActive {
		t.Fatalf("state=%v err=%v", state, err)
	}

	bad := func(context.Context, execx.Request) (execx.Result, error) {
		return execx.Result{Stdout: []byte("ActiveState=active\n")}, nil
	}
	if _, err := InspectAgent(context.Background(), bad, "/usr/bin/systemctl", nil); err == nil {
		t.Fatal("partial output accepted")
	}
}
