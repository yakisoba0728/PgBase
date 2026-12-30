package durablefile

import (
	"context"
	"io"
	"sync"
)

// ContextReader checks cancellation before each read of a potentially large
// file or stream. A blocked Read still depends on the underlying reader.
func ContextReader(ctx context.Context, source io.Reader) io.Reader {
	return contextReader{ctx: ctx, source: source}
}

type contextReader struct {
	ctx    context.Context
	source io.Reader
}

func (r contextReader) Read(buffer []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.source.Read(buffer)
}

// ReleaseOnClose transfers a storage lease to a stream. Close always returns
// the first close result, and releases the lease once after closing the body.
func ReleaseOnClose(body io.ReadCloser, release func()) io.ReadCloser {
	return &leasedReader{Reader: body, close: sync.OnceValue(func() error {
		defer release()
		return body.Close()
	})}
}

type leasedReader struct {
	io.Reader
	close func() error
}

func (r *leasedReader) Close() error { return r.close() }
