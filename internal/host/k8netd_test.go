package host

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/moeryomenko/k8labs/internal/execx"
)

func TestK8netdInspection(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "k8snet"), 0o700); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(root, "k8snet", "control.sock")

	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = listener.Close() }()

	run := func(_ context.Context, r execx.Request) (execx.Result, error) {
		if r.Args[len(r.Args)-1] != K8netdService {
			t.Fatalf("wrong unit %v", r.Args)
		}

		return execx.Result{Stdout: []byte("LoadState=loaded\nActiveState=active\nSubState=running\n")}, nil
	}

	state, err := InspectK8netd(context.Background(), run, "/usr/bin/systemctl", nil, root)
	if err != nil || !state.SocketReady {
		t.Fatalf("state=%v err=%v", state, err)
	}

	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}

	if err = os.WriteFile(path, []byte("not a socket"), 0o600); err != nil {
		t.Fatal(err)
	}

	state, err = InspectK8netd(context.Background(), run, "/usr/bin/systemctl", nil, root)
	if err != nil || state.SocketReady {
		t.Fatalf("state=%v err=%v", state, err)
	}
}
