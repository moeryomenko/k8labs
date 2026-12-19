package guest

import (
	"context"
	"errors"
	"time"
)

// Handler implements one pre-registered guest operation; the transport does
// not accept shell code or arbitrary command lines.
type Handler interface {
	Handle(context.Context, Request) (string, error)
}
type Server struct {
	BootID     func(context.Context) (string, error)
	Now        func() time.Time
	Operations map[string]Handler
}

// Handle checks the current boot identity before dispatch. Implementations of
// mutation handlers must supply their own journal, watchdog, and readback.
func (s Server) Handle(ctx context.Context, r Request) (Response, error) {
	var zero Response
	if s.BootID == nil || s.Now == nil {
		return zero, errors.New("missing guest dependencies")
	}

	if err := r.Validate(s.Now()); err != nil {
		return zero, err
	}

	h, ok := s.Operations[r.Operation]
	if !ok || h == nil {
		return zero, errors.New("unknown guest operation")
	}

	if err := ctx.Err(); err != nil {
		return zero, err
	}

	ctx, cancel := context.WithDeadline(ctx, r.Deadline)
	defer cancel()

	resp, respErr := executeGuestRequest(s, ctx, r, h)
	if respErr != nil {
		return zero, respErr
	}

	if err := ctx.Err(); err != nil {
		return zero, err
	}

	return resp, nil
}

func executeGuestRequest(s Server, ctx context.Context, r Request, h Handler) (Response, error) {
	boot, err := s.BootID(ctx)
	if err != nil {
		return Response{}, err
	}

	if boot != r.Identity.BootID {
		return Response{}, errors.New("guest boot identity changed")
	}

	if err := ctx.Err(); err != nil {
		return Response{}, err
	}

	state, err := h.Handle(ctx, r)
	if err != nil {
		return Response{}, err
	}

	if err := ctx.Err(); err != nil {
		return Response{}, err
	}

	if state == "" {
		return Response{}, errors.New("missing guest state")
	}

	resp := Response{Version: Version, Identity: r.Identity, State: state}
	if r.Method == Collect {
		if h, ok := h.(interface {
			Evidence(context.Context, Request) ([]Artifact, error)
		}); ok {
			resp.Evidence, err = h.Evidence(ctx, r)
			if err != nil {
				return Response{}, err
			}
		}
	}

	return resp, nil
}
