package guest

import (
	"context"
	"testing"
	"time"
)

type fake func(context.Context, Request) (Response, error)

func (f fake) Call(ctx context.Context, r Request) (Response, error) { return f(ctx, r) }
func TestIdentityAndDeadline(t *testing.T) {
	now := time.Now()
	r := Request{
		Version:   Version,
		Method:    Start,
		Identity:  Identity{RunID: "run", AttemptID: "a", OperationID: "op", BootID: "boot"},
		Deadline:  now.Add(time.Minute),
		Operation: "workload",
	}

	ctx, cancel := context.WithDeadline(context.Background(), r.Deadline)
	defer cancel()

	calls := 0
	original := r.Identity

	transport := fake(func(context.Context, Request) (Response, error) {
		calls++
		return Response{Version: Version, Identity: original, State: statusStarted}, nil
	})
	if _, err := Call(ctx, transport, r, now); err != nil || calls != 1 {
		t.Fatal(err)
	}

	r.Identity.BootID = "other"
	if _, err := Call(ctx, transport, r, now); err == nil {
		t.Fatal("wrong boot accepted")
	}

	r.Deadline = now
	if _, err := Call(ctx, transport, r, now); err == nil || calls != 2 {
		t.Fatal("expired request sent")
	}
}

type handler func(context.Context, Request) (string, error)

func (h handler) Handle(ctx context.Context, r Request) (string, error) { return h(ctx, r) }
func TestServerRejectsChangedBootBeforeDispatch(t *testing.T) {
	now := time.Now()
	calls := 0
	s := Server{
		Now:    func() time.Time { return now },
		BootID: func(context.Context) (string, error) { return "new-boot", nil },
		Operations: map[string]Handler{
			"fixture": handler(func(context.Context, Request) (string, error) { calls++; return "done", nil }),
		},
	}

	req := Request{
		Version:   Version,
		Method:    Prepare,
		Identity:  Identity{RunID: "r", AttemptID: "a", OperationID: "o", BootID: "old-boot"},
		Deadline:  now.Add(time.Minute),
		Operation: "fixture",
	}
	if _, err := s.Handle(context.Background(), req); err == nil || calls != 0 {
		t.Fatalf("err=%v calls=%d", err, calls)
	}
}
