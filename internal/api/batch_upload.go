package api

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/yakisoba0728/PgBase/internal/filestore"
	"github.com/yakisoba0728/PgBase/internal/identity"
)

const batchStagedCleanupTimeout = time.Second

type namedStagedFiles map[string]filestore.StagedFile

func (s namedStagedFiles) files() []filestore.StagedFile {
	result := make([]filestore.StagedFile, 0, len(s))
	for _, file := range s {
		result = append(result, file)
	}
	return result
}

// cleanupStaged preserves request-independent staged-file hygiene while
// bounding a backend stall. Cleanup remains best effort so API results keep
// their established status and error contracts.
func (e recordEndpoints) cleanupStaged(r *http.Request, staged namedStagedFiles) {
	if len(staged) == 0 || e.files == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), batchStagedCleanupTimeout)
	defer cancel()
	_ = e.files.Cleanup(ctx, staged.files())
}

func (e recordEndpoints) decodeBatch(r *http.Request, principal identity.Subject, staged namedStagedFiles) (batchInput, error) {
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if media != "multipart/form-data" {
		var input batchInput
		err := decodeStrictJSON(r, &input)
		return input, err
	}
	if e.files == nil {
		return batchInput{}, errors.New("files unavailable")
	}
	reader, err := r.MultipartReader()
	if err != nil {
		return batchInput{}, err
	}
	var input batchInput
	seen := map[string]bool{}
	// An anonymous batch writes nothing to disk or storage until every target
	// collection passed the admission preflight, so its requests part must come
	// before any file part. A file part ahead of it is refused rather than held:
	// holding spooled parts would keep one open temporary file per part, and
	// the part count is unbounded. Every admitted part is spooled, staged and
	// released before the next one is read.
	admitted := e.access == nil || principal.Kind != identity.Anonymous
	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return batchInput{}, err
		}
		name := part.FormName()
		if name == "" || seen[name] {
			return batchInput{}, errors.Join(errors.New("duplicate part"), part.Close())
		}
		seen[name] = true
		if name == "requests" {
			data, readErr := io.ReadAll(io.LimitReader(part, maximumBatchRequestBytes+1))
			closeErr := part.Close()
			if len(data) > maximumBatchRequestBytes {
				markRequestTooLarge(r)
			}
			if readErr != nil || closeErr != nil || len(data) > maximumBatchRequestBytes || part.FileName() != "" || decodeStrictJSONBytes(data, &input) != nil {
				return batchInput{}, errors.New("invalid requests")
			}
			continue
		}
		filename := multipartUploadFilename(part)
		if filename == "" {
			return batchInput{}, errors.Join(errors.New("file name required"), part.Close())
		}
		if !admitted {
			if !seen["requests"] {
				return batchInput{}, errors.Join(errors.New("anonymous batch files must follow the requests part"), part.Close())
			}
			if err := e.anonymousBatchAdmission(r, input); err != nil {
				return batchInput{}, errors.Join(err, part.Close())
			}
			admitted = true
		}
		if err := e.stageBatchPart(r, principal, part, filename, staged); err != nil {
			return batchInput{}, err
		}
	}
	if !seen["requests"] {
		return batchInput{}, errors.New("requests missing")
	}
	return input, nil
}

// batchAdmissionError carries an anonymous admission preflight failure out of
// multipart decoding. A malformed failure is answered as the invalid request
// the handler would have reported after staging; any other failure is the
// record service's own admission result.
type batchAdmissionError struct {
	err       error
	malformed bool
}

func (e *batchAdmissionError) Error() string { return e.err.Error() }
func (e *batchAdmissionError) Unwrap() error { return e.err }

// anonymousBatchAdmission preflights every target collection of an anonymous
// multipart batch before any file reaches storage. It mirrors the order in
// which the handler used to fail after staging: an unparseable request or a
// collection the file service cannot resolve was an invalid request (the
// attachment extraction rejects it before the record service runs), and only
// then did the record service apply admission. A batch that names no
// resolvable target is refused here too, so it cannot stage files first.
func (e recordEndpoints) anonymousBatchAdmission(r *http.Request, input batchInput) error {
	collections := make([]string, 0, len(input.Operations)+len(input.Requests))
	for _, operation := range input.Operations {
		collections = append(collections, operation.Collection)
	}
	for _, request := range input.Requests {
		item, valid := batchHTTPRequestOperation(request)
		if !valid {
			return &batchAdmissionError{err: errors.New("invalid batch request"), malformed: true}
		}
		collections = append(collections, item.Collection)
	}
	if len(collections) == 0 {
		return &batchAdmissionError{err: errors.New("empty batch"), malformed: true}
	}
	for _, name := range collections {
		if _, err := e.files.CollectionID(r.Context(), name); err != nil {
			return &batchAdmissionError{err: err, malformed: true}
		}
	}
	if err := e.anonymousWriteAdmission(r, collections...); err != nil {
		return &batchAdmissionError{err: err}
	}
	return nil
}

// stageBatchPart owns one temporary file. Register the staged upload with
// the request before closing the spool so even a close or removal failure
// leaves the remote file reachable by cleanup.
func (e recordEndpoints) stageBatchPart(r *http.Request, principal identity.Subject, part *multipart.Part, filename string, staged namedStagedFiles) (err error) {
	temporary, err := os.CreateTemp("", "pgbase-batch-upload-*")
	if err != nil {
		return errors.Join(err, part.Close())
	}
	defer func() {
		cleanupErr := errors.Join(temporary.Close(), os.Remove(temporary.Name()))
		if err == nil {
			err = cleanupErr
		}
	}()
	const maxFileBytes = 100 << 20
	hash := sha256.New()
	size, copyErr := io.Copy(io.MultiWriter(temporary, hash), io.LimitReader(part, maxFileBytes+1))
	copyErr = errors.Join(copyErr, part.Close())
	if copyErr != nil || size > maxFileBytes {
		if size > maxFileBytes {
			markRequestTooLarge(r)
		}
		return errors.Join(errors.New("part too large"), copyErr)
	}
	if _, err := temporary.Seek(0, io.SeekStart); err != nil {
		return err
	}
	contentType, _, _ := strings.Cut(part.Header.Get("Content-Type"), ";")
	upload := filestore.Upload{Filename: filename, ContentType: strings.TrimSpace(contentType), Size: size, Body: temporary}
	copy(upload.SHA256[:], hash.Sum(nil))
	file, err := e.files.Stage(r.Context(), principal, upload)
	if err != nil {
		return err
	}
	staged[part.FormName()] = file
	return nil
}
