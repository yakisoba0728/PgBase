package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"time"

	"github.com/yakisoba0728/PgBase/internal/filestore"
	"github.com/yakisoba0728/PgBase/internal/recordops"
	"github.com/yakisoba0728/PgBase/internal/responseprojection"
	"github.com/yakisoba0728/PgBase/internal/runtimesettings"
)

const maximumBatchRequestBytes = maximumRecordRequestBytes
const maximumMultipartBatchRequestBytes = runtimesettings.MaximumBatchBodyBytes

type batchRecordService interface {
	Batch(context.Context, recordops.BatchRequest) ([]recordops.MutationResult, error)
}
type batchSettings interface {
	Get() runtimesettings.Settings
}

type batchInput struct {
	Operations []batchOperationInput `json:"operations"`
	Requests   []batchHTTPRequest    `json:"requests"`
}

type batchHTTPRequest struct {
	Method  string                     `json:"method"`
	URL     string                     `json:"url"`
	Body    map[string]json.RawMessage `json:"body"`
	Headers map[string]string          `json:"headers"`
}

type batchOperationInput struct {
	Operation          string                     `json:"operation"`
	Collection         string                     `json:"collection"`
	ID                 string                     `json:"id"`
	Input              map[string]json.RawMessage `json:"input"`
	IdempotencyKey     string                     `json:"idempotencyKey"`
	IfMatch            string                     `json:"ifMatch"`
	MatchFilter        string                     `json:"matchFilter"`
	IdempotencyContext []byte                     `json:"-"`
	SidecarFields      []string                   `json:"-"`
}

// batchRequestLimit is the whole-request cap for one batch. The configured
// maxBodyBytes, which reaches 148 MiB so a multipart batch can carry a 100 MiB
// file, applies to multipart bodies. A JSON batch has no file parts and is
// read and decoded whole in memory, so it keeps the 48 MiB record-document cap
// the multipart requests part also has, or the configured value when lower.
func batchRequestLimit(media string, configuredMaximum int64, configured bool) int64 {
	if media == "multipart/form-data" {
		if configured {
			return configuredMaximum
		}
		return maximumMultipartBatchRequestBytes
	}
	if configured && configuredMaximum < maximumBatchRequestBytes {
		return configuredMaximum
	}
	return maximumBatchRequestBytes
}

// batch is shared by administrator and public-user routes. The router applies
// each route's normal principal middleware before entering this handler.
func (e recordEndpoints) batch(w http.ResponseWriter, r *http.Request) {
	settings := runtimesettings.Default().Batch
	if e.settings != nil {
		settings = e.settings.Get().Batch
		if !settings.Enabled {
			writeAPIError(w, r, APIError{Status: http.StatusServiceUnavailable, Code: "batch_disabled", Message: "Batch requests are disabled"})
			return
		}
		if settings.TimeoutMS > 0 {
			ctx, cancel := context.WithTimeout(r.Context(), time.Duration(settings.TimeoutMS)*time.Millisecond)
			defer cancel()
			r = r.WithContext(ctx)
		}
	}
	projection, ok := compileMutationProjection(w, r)
	if !ok {
		return
	}
	service, ok := e.service.(batchRecordService)
	if !ok || service == nil {
		writeRecordError(w, r, errors.New("batch record service is unavailable"))
		return
	}
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	limit := batchRequestLimit(media, settings.MaxBodyBytes, e.settings != nil)
	r = limitRequestBody(w, r, limit)
	if r.ContentLength > limit {
		writeAPIError(w, r, requestTooLargeError)
		return
	}
	principal, ok := recordPrincipal(w, r)
	if !ok {
		return
	}
	if media == "multipart/form-data" {
		if gated, ok := e.files.(interface {
			BeginStorageOperation(context.Context) (context.Context, func(), error)
		}); ok {
			ctx, release, err := gated.BeginStorageOperation(r.Context())
			if err != nil {
				writeRecordError(w, r, err)
				return
			}
			defer release()
			r = r.WithContext(ctx)
		}
	}
	// The storage admission remains held through cleanup, including hook
	// vetoes, malformed late parts and panics during the transaction.
	staged := namedStagedFiles{}
	defer e.cleanupStaged(r, staged)
	input, err := e.decodeBatch(r, principal, staged)
	if err != nil {
		var admission *batchAdmissionError
		if errors.As(err, &admission) && !admission.malformed {
			writeRecordError(w, r, admission.err)
		} else {
			writeInvalidRequest(w, r)
		}
		return
	}
	plan, ok := e.prepareBatch(r.Context(), principal, input, staged, settings.MaxRequests)
	if !ok {
		writeInvalidRequest(w, r)
		return
	}
	event := &BatchRequestEvent{Actor: principal, RequestID: requestID(r.Context()), Operations: plan.operations}
	finish, err := beginLifecycle(r.Context(), e.hooks, "record.batch", event)
	if err != nil {
		finish(err)
		writeRecordError(w, r, err)
		return
	}
	if e.hooks != nil {
		if err := plan.validateHookOperations(event.Operations, settings.MaxRequests); err != nil {
			finish(err)
			writeInvalidRequest(w, r)
			return
		}
	}
	var statuses []int
	if len(input.Requests) > 0 {
		statuses = batchHTTPStatuses(event.Operations)
	}
	var response []byte
	err = finishLifecycle(finish, func() error {
		results, err := service.Batch(r.Context(), recordops.BatchRequest{
			Principal: principal, RequestID: requestID(r.Context()), Operations: event.Operations, Participants: plan.participants, RuleContext: ruleRequestContext(r),
			PrepareResponse: func(results []recordops.MutationResult) error {
				var err error
				response, err = encodeBatchResponse(results, statuses, projection, maximumBatchResponseBytes)
				return err
			},
		})
		if e.hooks != nil {
			event.Results = SnapshotMutationResults(results)
		}
		return err
	})
	if err != nil {
		if errors.Is(err, errResponseTooLarge) {
			writeAPIError(w, r, APIError{Status: http.StatusBadRequest, Code: "response_too_large", Message: "Batch response exceeds the limit"})
			return
		}
		writeBatchError(w, r, err)
		return
	}
	if len(staged) > 0 {
		e.files.CompleteStaged(staged.files(), nil)
	}
	writeJSONHeader(w, http.StatusOK)
	_, _ = w.Write(response)
}

// writeBatchError answers a failed batch transaction. The file participant
// attaches staged files inside that transaction, so its file-service
// refusals (an anonymous caller may not attach files, a field limit, a
// missing record) reach here as filestore sentinels; they get the status and
// code the file endpoints use instead of an internal error. Everything else
// is a record error.
func writeBatchError(w http.ResponseWriter, r *http.Request, err error) {
	for _, sentinel := range []error{filestore.ErrInvalid, filestore.ErrTooLarge, filestore.ErrTooMany, filestore.ErrRequired, filestore.ErrDenied, filestore.ErrNotFound, filestore.ErrImageBusy} {
		if errors.Is(err, sentinel) {
			writeFileError(w, r, err)
			return
		}
	}
	writeRecordError(w, r, err)
}

func encodeBatchResponse(results []recordops.MutationResult, statuses []int, projection responseprojection.Projection, maximumBytes int) ([]byte, error) {
	const suffix = "]}\n"
	var response bytes.Buffer
	response.WriteString(`{"results":[`)
	for index, result := range results {
		if index > 0 {
			response.WriteByte(',')
		}
		item := batchResult{EventID: result.EventID.String()}
		if len(statuses) > 0 {
			item.Status = statuses[index]
		}
		if result.Record != nil {
			if len(statuses) > 0 {
				item.Body, _ = projection.Apply(result.Record.Data).(map[string]any)
				item.Headers = map[string]string{"ETag": result.Record.ETag}
			} else {
				item.Record, _ = projection.Apply(result.Record.Data).(map[string]any)
			}
			item.ETag = result.Record.ETag
			item.Version = result.Record.Version
		}
		encoded, err := json.Marshal(item)
		if err != nil {
			return nil, err
		}
		if response.Len()+len(encoded)+len(suffix) > maximumBytes {
			return nil, errResponseTooLarge
		}
		response.Write(encoded)
	}
	response.WriteString(suffix)
	return response.Bytes(), nil
}

type batchResult struct {
	Status  int               `json:"status,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    any               `json:"body,omitempty"`
	EventID string            `json:"eventId"`
	Record  map[string]any    `json:"record,omitempty"`
	ETag    string            `json:"etag,omitempty"`
	Version int64             `json:"version,omitempty"`
}
