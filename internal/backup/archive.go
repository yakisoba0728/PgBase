package backup

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/yakisoba0728/PgBase/internal/durablefile"
)

const MaximumArchiveBytes int64 = 2 << 30

// Expanded bytes include tar metadata, padding and terminators as well as
// regular-file payloads. Pack and Unpack enforce the same stream budget.
const maximumUnpackedBytes int64 = 8 << 30
const maximumArchiveEntries = 100_000

// Pack emits a portable, verified backup directory. The archive contains no
// absolute paths, links, permissions, credentials, or deployment configuration.
// The destination must be discarded if Pack returns an error.
func Pack(ctx context.Context, directory string, destination io.Writer) error {
	return packArchive(ctx, directory, destination, maximumUnpackedBytes)
}

func packArchive(ctx context.Context, directory string, destination io.Writer, maximumExpanded int64) error {
	_, err := packVerifiedArchive(ctx, directory, destination, maximumExpanded)
	return err
}

func packVerifiedArchive(ctx context.Context, directory string, destination io.Writer, maximumExpanded int64) (_ Manifest, resultErr error) {
	manifest, encoded, artifacts, err := readBackupLayout(ctx, directory)
	if err != nil {
		return Manifest{}, err
	}
	if len(manifest.Files) > maximumArchiveEntries-2 {
		return Manifest{}, errors.New("backup archive exceeds limit")
	}
	remaining := maximumExpanded - int64(len(encoded))
	for _, file := range artifacts {
		if file.Size > remaining {
			return Manifest{}, errors.New("backup archive exceeds limit")
		}
		remaining -= file.Size
	}
	gz := gzip.NewWriter(&boundedArchiveWriter{writer: destination, remaining: MaximumArchiveBytes})
	tw := tar.NewWriter(&boundedArchiveWriter{writer: gz, remaining: maximumExpanded})
	defer func() { resultErr = errors.Join(resultErr, tw.Close(), gz.Close()) }()
	if err = tw.WriteHeader(&tar.Header{Name: "manifest.json", Mode: 0600, Size: int64(len(encoded)), Typeflag: tar.TypeReg}); err != nil {
		return Manifest{}, err
	}
	if _, err = tw.Write(encoded); err != nil {
		return Manifest{}, err
	}
	for _, entry := range artifacts {
		if err = tw.WriteHeader(&tar.Header{Name: entry.Path, Mode: 0600, Size: entry.Size, Typeflag: tar.TypeReg}); err != nil {
			return Manifest{}, err
		}
		if err := copyVerifiedArtifact(ctx, tw, directory, entry); err != nil {
			return Manifest{}, err
		}
	}
	return manifest, nil
}

// Unpack accepts only a bounded manifest, database dump and object tree. Every
// entry is created exclusively under a new directory, and Verify rejects missing
// objects, duplicates, extra objects and checksum mismatch before use.
func Unpack(ctx context.Context, source io.Reader, directory string) error {
	return unpackArchive(ctx, source, directory, maximumUnpackedBytes)
}

func unpackArchive(ctx context.Context, source io.Reader, directory string, maximumExpanded int64) error {
	_, err := unpackVerifiedArchive(ctx, source, directory, maximumExpanded)
	return err
}

// Return the verified manifest with the extracted files. Recovery can issue
// the missing receipt without rereading a second copy of the inventory.
func unpackVerifiedArchive(ctx context.Context, source io.Reader, directory string, maximumExpanded int64) (_ Manifest, resultErr error) {
	if err := os.Mkdir(directory, 0700); err != nil {
		return Manifest{}, err
	}
	complete := false
	defer func() {
		if !complete {
			resultErr = errors.Join(resultErr, os.RemoveAll(directory))
		}
	}()
	if err := os.Mkdir(filepath.Join(directory, "files"), 0700); err != nil {
		return Manifest{}, err
	}
	if err := extractArchive(ctx, source, directory, maximumExpanded); err != nil {
		return Manifest{}, err
	}
	manifest, err := VerifyContext(ctx, directory)
	if err != nil {
		return Manifest{}, err
	}
	complete = true
	return manifest, nil
}

func extractArchive(ctx context.Context, source io.Reader, directory string, maximumExpanded int64) (resultErr error) {
	limited := &io.LimitedReader{R: durablefile.ContextReader(ctx, source), N: MaximumArchiveBytes + 1}
	gz, err := gzip.NewReader(limited)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, gz.Close()) }()
	// Next may consume arbitrarily many local PAX/GNU metadata headers before
	// returning a regular entry. Bound the entire expanded stream, not only
	// payload sizes visible to the extraction loop. One sentinel byte makes an
	// exhausted budget distinguishable from a genuine, checksum-validated EOF.
	expanded := &io.LimitedReader{R: durablefile.ContextReader(ctx, gz), N: maximumExpanded + 1}
	if err := extractEntries(ctx, tar.NewReader(expanded), directory, maximumExpanded); err != nil {
		return err
	}
	// With no extra uncompressed byte, reading to EOF validates the gzip CRC.
	// One extra byte already makes this archive invalid: draining a trailing
	// compressed member would inflate attacker-controlled junk outside the
	// per-entry expanded-size budget.
	n, err := io.Copy(io.Discard, io.LimitReader(expanded, 1))
	if err != nil {
		return err
	}
	if n != 0 || limited.N <= 0 || expanded.N <= 0 {
		return errors.New("invalid or oversized backup archive")
	}
	return nil
}

func extractEntries(ctx context.Context, tr *tar.Reader, directory string, maximumExpanded int64) error {
	var total int64
	count := 0
	for {
		header, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		count++
		if count > maximumArchiveEntries || header.Typeflag != tar.TypeReg || header.Size < 0 {
			return errors.New("invalid backup archive entry")
		}
		name, err := cleanRelative(header.Name)
		if err != nil {
			return err
		}
		if name != "manifest.json" && name != "database.dump" && !strings.HasPrefix(header.Name, "files/") {
			return errors.New("unexpected backup archive entry")
		}
		// Compare before adding: an attacker-controlled tar size can be close
		// to MaxInt64 and wrap a cumulative total past the extraction budget.
		if header.Size > maximumExpanded-total || (name == "manifest.json" && header.Size > maximumManifestBytes) {
			return errors.New("backup archive exceeds limit")
		}
		total += header.Size
		path := filepath.Join(directory, name)
		if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return err
		}
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(file, durablefile.ContextReader(ctx, tr))
		if err = errors.Join(copyErr, file.Close()); err != nil {
			return err
		}
	}
	return nil
}

// Bound both tar and compressed output: a verified directory can exceed the
// stream budgets once framing or compression overhead is included.
type boundedArchiveWriter struct {
	writer    io.Writer
	remaining int64
}

func (w *boundedArchiveWriter) Write(data []byte) (int, error) {
	if int64(len(data)) > w.remaining {
		return 0, errors.New("backup archive exceeds limit")
	}
	n, err := w.writer.Write(data)
	w.remaining -= int64(n)
	return n, err
}
