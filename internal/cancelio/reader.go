// Package cancelio adapts readers to check cancellation between reads.
package cancelio

import (
	"context"
	"io"
)

type reader struct {
	check  func() error
	source io.Reader
}

// Reader checks ctx before each read. A blocked source must provide its own
// interruption mechanism.
func Reader(ctx context.Context, source io.Reader) io.Reader {
	return reader{check: ctx.Err, source: source}
}

func (r reader) Read(p []byte) (int, error) {
	if err := r.check(); err != nil {
		return 0, err
	}

	return r.source.Read(p)
}
