//go:build linux

package guest

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/execx"
)

func TestSSHUsesFixedVerifiedHelper(t *testing.T) {
	deadline := time.Now().Add(time.Minute)

	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()

	req := Request{
		Version:   Version,
		Method:    Inspect,
		Operation: "identity",
		Identity:  Identity{RunID: "r", AttemptID: "a", OperationID: "o", BootID: "b"},
		Deadline:  deadline,
	}
	calls := 0

	s := SSH{
		Binary:     "/usr/bin/ssh",
		KnownHosts: "/trusted/known_hosts",
		PrivateKey: "/trusted/key",
		Target:     "guest@node.example",
		Run: func(_ context.Context, r execx.Request) (execx.Result, error) {
			calls++

			joined := strings.Join(r.Args, " ")
			for _, part := range []string{"StrictHostKeyChecking=yes", "UserKnownHostsFile=/trusted/known_hosts", "BatchMode=yes", "/usr/local/bin/k8labs-guest"} {
				if !strings.Contains(joined, part) {
					t.Fatalf("missing %s", part)
				}
			}

			var in Request
			if err := json.Unmarshal(r.Stdin, &in); err != nil || in.Identity != req.Identity {
				t.Fatalf("request %v %v", in, err)
			}

			out, _ := json.Marshal(Response{Version: Version, Identity: req.Identity, State: "ready"})

			return execx.Result{Stdout: out}, nil
		},
	}
	if _, err := s.Call(ctx, req); err != nil {
		t.Fatal(err)
	}

	s.Target = "-oProxyCommand=bad"
	if _, err := s.Call(ctx, req); err == nil || calls != 1 {
		t.Fatalf("invalid target accepted: %v", err)
	}
}
