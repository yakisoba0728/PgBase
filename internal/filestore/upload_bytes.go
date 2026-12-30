package filestore

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"io"
)

// writeVerifiedUpload owns byte validation for both pre-record staging and
// direct uploads. The caller owns durable cleanup and metadata publication.
func (s *Service) writeVerifiedUpload(ctx context.Context, file File, body io.Reader) error {
	counted := &countingReader{reader: body, maximum: s.options.MaximumBytes}
	hash := sha256.New()
	if err := putObject(ctx, s.objects, file.ObjectKey, io.TeeReader(counted, hash), file.Size); err != nil {
		if errors.Is(counted.err, ErrTooLarge) {
			return ErrTooLarge
		}
		// A sized transport rejects a body whose length differs from the
		// declared size. That is the client's invalid upload, not a storage
		// failure, exactly as the post-write size check reports it.
		if counted.eof && counted.count != file.Size {
			return ErrInvalid
		}
		return err
	}
	if counted.count != file.Size || !hmac.Equal(hash.Sum(nil), file.SHA256[:]) {
		return ErrInvalid
	}
	return s.validateStoredType(ctx, file)
}

type countingReader struct {
	reader  io.Reader
	maximum int64
	count   int64
	err     error
	eof     bool
}

func (r *countingReader) Read(buffer []byte) (int, error) {
	if r.count >= r.maximum+1 {
		r.err = ErrTooLarge
		return 0, r.err
	}
	remaining := r.maximum + 1 - r.count
	if int64(len(buffer)) > remaining {
		buffer = buffer[:remaining]
	}
	n, err := r.reader.Read(buffer)
	r.count += int64(n)
	if errors.Is(err, io.EOF) {
		r.eof = true
	}
	if r.count > r.maximum {
		r.err = ErrTooLarge
		return n, r.err
	}
	return n, err
}
