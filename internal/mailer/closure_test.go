package mailer

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"mime/multipart"
	"strings"
	"testing"
)

func TestAttachmentMIMEBase64LineLength(t *testing.T) {
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	original := bytes.Repeat([]byte{0, 1, 2, 255}, 1024)
	if err := writeMailPart(w, "application/octet-stream", "data.bin", original, true); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	r := multipart.NewReader(&body, w.Boundary())
	p, err := r.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := io.ReadAll(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(encoded), "\r\n") {
		if len(line) > 76 {
			t.Fatalf("MIME line length=%d", len(line))
		}
	}
	decoded, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, bytes.NewReader(encoded)))
	if err != nil || !bytes.Equal(decoded, original) {
		t.Fatalf("roundtrip failed: %v", err)
	}
}

type smtpDataWriter struct {
	writeErr error
	closeErr error
	closes   int
}

func (w *smtpDataWriter) Write(p []byte) (int, error) {
	if w.writeErr != nil {
		return 0, w.writeErr
	}
	return len(p), nil
}

func (w *smtpDataWriter) Close() error {
	w.closes++
	return w.closeErr
}

func TestSMTPDataClosesOnceAndKeepsTheFirstError(t *testing.T) {
	writeErr, closeErr := errors.New("write failed"), errors.New("server response")
	for _, tc := range []struct {
		stage                    string
		body                     string
		writeErr, closeErr, want error
	}{
		{"write", strings.Repeat("x", 8192), writeErr, closeErr, writeErr},
		{"flush", "small", writeErr, closeErr, writeErr},
		{"finish", "small", nil, closeErr, closeErr},
		{"", "small", nil, nil, nil},
	} {
		dst := &smtpDataWriter{writeErr: tc.writeErr, closeErr: tc.closeErr}
		err := writeSMTPData(dst, tc.body)
		if dst.closes != 1 || !errors.Is(err, tc.want) || err != nil && !strings.HasPrefix(err.Error(), tc.stage+" SMTP message:") {
			t.Fatalf("stage %q: closes = %d, err = %v", tc.stage, dst.closes, err)
		}
	}
}

func TestAttachmentEncodingPreservesPaddingAndLineEndings(t *testing.T) {
	for _, size := range []int{0, 1, 2, 3, 56, 57, 58, 59, 113, 114, 115} {
		data := bytes.Repeat([]byte{0xFC}, size)
		var got strings.Builder
		if err := writeBase64Lines(&got, data); err != nil {
			t.Fatal(err)
		}
		full := base64.StdEncoding.EncodeToString(data)
		var want strings.Builder
		for len(full) > 0 {
			end := min(76, len(full))
			want.WriteString(full[:end] + "\r\n")
			full = full[end:]
		}
		if got.String() != want.String() {
			t.Fatalf("%d bytes encoded as %q, want %q", size, got.String(), want.String())
		}
	}
}
