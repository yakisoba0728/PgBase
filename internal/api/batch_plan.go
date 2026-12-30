package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/yakisoba0728/PgBase/internal/identity"
	"github.com/yakisoba0728/PgBase/internal/recordops"
)

var batchRecordURL = regexp.MustCompile(`^/api/(v1|admin)/collections/([a-z][a-z0-9_]{0,47})/records(?:/([^/?#]+))?$`)

// Both wire formats become the same ordered operations before attachments
// are extracted. Only the response framing depends on the original format.
func (input batchInput) items(maximum int) ([]batchOperationInput, bool) {
	if (len(input.Operations) == 0) == (len(input.Requests) == 0) ||
		len(input.Operations)+len(input.Requests) > maximum {
		return nil, false
	}
	if len(input.Operations) != 0 {
		return input.Operations, true
	}
	items := make([]batchOperationInput, len(input.Requests))
	for i, request := range input.Requests {
		item, ok := batchHTTPRequestOperation(request)
		if !ok {
			return nil, false
		}
		items[i] = item
	}
	return items, true
}

type batchPlan struct {
	operations   []recordops.BatchOperation
	participants []recordops.BatchParticipant
	bindings     batchAttachmentBindings
	identities   batchIdentities
}

func (e recordEndpoints) prepareBatch(ctx context.Context, principal identity.Subject, input batchInput, staged namedStagedFiles, maximum int) (batchPlan, bool) {
	items, ok := input.items(maximum)
	if !ok {
		return batchPlan{}, false
	}
	attachments, err := extractBatchAttachments(ctx, e.files, items, staged)
	if err != nil {
		return batchPlan{}, false
	}
	plan := batchPlan{operations: make([]recordops.BatchOperation, len(items))}
	for i, item := range items {
		operation, ok := batchOperation(item)
		if !ok {
			return batchPlan{}, false
		}
		plan.operations[i] = operation
	}
	if len(attachments) > 0 {
		participant := &fileBatchParticipant{service: e.files, principal: principal, attachments: attachments}
		plan.participants = []recordops.BatchParticipant{participant}
	}
	if e.hooks != nil {
		if len(attachments) > 0 {
			plan.bindings = newBatchAttachmentBindings(plan.operations)
		}
		plan.identities = captureBatchIdentities(plan.operations)
	}
	return plan, true
}

func (p batchPlan) validateHookOperations(operations []recordops.BatchOperation, maximum int) error {
	switch {
	case len(operations) == 0 || len(operations) > maximum:
		return errors.New("batch hook changed the request count beyond its limit")
	case p.bindings != nil && !p.bindings.compatible(operations):
		return errors.New("batch hook changed a multipart attachment binding")
	case !p.identities.restore(operations):
		return errors.New("batch hook changed an idempotency identity")
	}
	return nil
}

// Hooks may change the operation count or method. Compute HTTP statuses
// from the final list seen by the service.
func batchHTTPStatuses(operations []recordops.BatchOperation) []int {
	statuses := make([]int, len(operations))
	for i, op := range operations {
		switch {
		case op.Create != nil:
			statuses[i] = http.StatusCreated
		case op.Delete != nil:
			statuses[i] = http.StatusNoContent
		default:
			statuses[i] = http.StatusOK
		}
	}
	return statuses
}

func batchHTTPRequestOperation(request batchHTTPRequest) (batchOperationInput, bool) {
	if len(request.Headers) > 4 {
		return batchOperationInput{}, false
	}
	for key := range request.Headers {
		if strings.EqualFold(key, "authorization") || strings.EqualFold(key, "cookie") {
			return batchOperationInput{}, false
		}
	}
	m := batchRecordURL.FindStringSubmatch(request.URL)
	if m == nil {
		return batchOperationInput{}, false
	}
	collection, id := m[2], m[3]
	if id != "" {
		var err error
		id, err = url.PathUnescape(id)
		if err != nil || id == "" || len(id) > 1024 {
			return batchOperationInput{}, false
		}
	}
	method := strings.ToUpper(request.Method)
	ifMatch := batchHeader(request.Headers, "If-Match")
	switch method {
	case "POST":
		if id != "" {
			return batchOperationInput{}, false
		}
		return batchOperationInput{Operation: "create", Collection: collection, Input: request.Body, IdempotencyKey: batchHeader(request.Headers, "Idempotency-Key")}, true
	case "PATCH":
		return batchOperationInput{Operation: "update", Collection: collection, ID: id, Input: request.Body, IfMatch: ifMatch}, id != ""
	case "PUT":
		return batchOperationInput{Operation: "upsert", Collection: collection, ID: id, Input: request.Body, IfMatch: ifMatch}, id != ""
	case "DELETE":
		return batchOperationInput{Operation: "delete", Collection: collection, ID: id, IfMatch: ifMatch}, id != "" && request.Body == nil
	default:
		return batchOperationInput{}, false
	}
}

func batchHeader(headers map[string]string, name string) string {
	for key, value := range headers {
		if strings.EqualFold(key, name) {
			return value
		}
	}
	return ""
}

func batchOperation(input batchOperationInput) (recordops.BatchOperation, bool) {
	if input.MatchFilter != "" && input.Operation != "delete" {
		return recordops.BatchOperation{}, false
	}
	switch input.Operation {
	case "create":
		if input.ID != "" || input.IfMatch != "" {
			return recordops.BatchOperation{}, false
		}
		return recordops.BatchOperation{Create: &recordops.CreateRequest{Collection: input.Collection, Input: input.Input, IdempotencyKey: input.IdempotencyKey, IdempotencyContext: input.IdempotencyContext}}, input.Collection != "" && input.Input != nil
	case "update", "delete", "upsert":
		if input.ID == "" || len(input.ID) > 1024 || input.Collection == "" {
			return recordops.BatchOperation{}, false
		}
		if input.IdempotencyKey != "" {
			return recordops.BatchOperation{}, false
		}
		var ifMatch recordops.EntityTagSet
		if input.IfMatch != "" {
			var ok bool
			ifMatch, ok = parseIfMatch(http.Header{"If-Match": []string{input.IfMatch}})
			if !ok {
				return recordops.BatchOperation{}, false
			}
		}
		if input.Operation == "delete" {
			if input.Input != nil {
				return recordops.BatchOperation{}, false
			}
			return recordops.BatchOperation{Delete: &recordops.DeleteRequest{
				Collection: input.Collection, PublicID: input.ID, IfMatch: ifMatch, MatchFilter: input.MatchFilter,
			}}, true
		}
		update := &recordops.UpdateRequest{
			Collection: input.Collection, PublicID: input.ID, Input: input.Input, IfMatch: ifMatch,
			SidecarFields: input.SidecarFields, SidecarContext: input.IdempotencyContext,
		}
		if input.Operation == "upsert" {
			return recordops.BatchOperation{Upsert: update}, input.Input != nil
		}
		return recordops.BatchOperation{Update: update}, input.Input != nil
	default:
		return recordops.BatchOperation{}, false
	}
}

// batchAttachmentBindings freezes operation routing metadata when a multipart
// request contains uploaded files. Attachments are indexed before hooks run;
// accepting a reordered or retargeted operation would attach a staged file to
// the wrong committed record. Input remains mutable and is revalidated by the
// record service.
type batchAttachmentBindings []batchAttachmentBinding

type batchAttachmentBinding struct {
	kind               string
	collection         string
	id                 uuid.UUID
	publicID           string
	idempotencyKey     string
	idempotencyContext []byte
	ifMatch            recordops.EntityTagSet
	matchFilter        string
	sidecarFields      []string
}

func newBatchAttachmentBindings(operations []recordops.BatchOperation) batchAttachmentBindings {
	bindings := make(batchAttachmentBindings, len(operations))
	for i, operation := range operations {
		binding := batchAttachmentBindingFor(operation)
		// All slices must be independent of in-place edits made by a hook.
		binding.ifMatch.Values = slices.Clone(binding.ifMatch.Values)
		binding.sidecarFields = slices.Clone(binding.sidecarFields)
		binding.idempotencyContext = slices.Clone(binding.idempotencyContext)
		bindings[i] = binding
	}
	return bindings
}

func batchAttachmentBindingFor(operation recordops.BatchOperation) batchAttachmentBinding {
	if create := operation.Create; create != nil {
		return batchAttachmentBinding{
			kind: "create", collection: create.Collection, id: create.ID,
			idempotencyKey: create.IdempotencyKey, idempotencyContext: create.IdempotencyContext,
		}
	}
	update, kind := operation.Update, "update"
	if update == nil {
		update, kind = operation.Upsert, "upsert"
	}
	if update != nil {
		return batchAttachmentBinding{
			kind: kind, collection: update.Collection, id: update.ID, publicID: update.PublicID,
			idempotencyContext: update.SidecarContext, ifMatch: update.IfMatch, sidecarFields: update.SidecarFields,
		}
	}
	if removal := operation.Delete; removal != nil {
		return batchAttachmentBinding{
			kind: "delete", collection: removal.Collection, id: removal.ID, publicID: removal.PublicID,
			ifMatch: removal.IfMatch, matchFilter: removal.MatchFilter,
		}
	}
	return batchAttachmentBinding{}
}

func (bindings batchAttachmentBindings) compatible(operations []recordops.BatchOperation) bool {
	if len(bindings) != len(operations) {
		return false
	}
	for i, expected := range bindings {
		actual := batchAttachmentBindingFor(operations[i])
		if expected.kind != actual.kind || expected.collection != actual.collection ||
			expected.id != actual.id || expected.publicID != actual.publicID ||
			expected.matchFilter != actual.matchFilter || expected.idempotencyKey != actual.idempotencyKey ||
			expected.ifMatch.Present != actual.ifMatch.Present || expected.ifMatch.Any != actual.ifMatch.Any ||
			!slices.Equal(expected.ifMatch.Values, actual.ifMatch.Values) ||
			!slices.Equal(expected.idempotencyContext, actual.idempotencyContext) ||
			!slices.Equal(expected.sidecarFields, actual.sidecarFields) {
			return false
		}
	}
	return true
}

// Only keyed creates bind an ordinary batch to an operation order. Without
// one, a hook may change both the length and the targets of a JSON batch.
type batchIdentities struct {
	count int
	keyed []batchIdentity
}

type batchIdentity struct {
	index      int
	create     *recordops.CreateRequest
	id         uuid.UUID
	collection string
	key        string
	context    []byte
}

func captureBatchIdentities(operations []recordops.BatchOperation) batchIdentities {
	identities := batchIdentities{count: len(operations)}
	for i, operation := range operations {
		if create := operation.Create; create != nil && create.IdempotencyKey != "" {
			identities.keyed = append(identities.keyed, batchIdentity{
				index: i, create: create, id: create.ID, collection: create.Collection,
				key: create.IdempotencyKey, context: slices.Clone(create.IdempotencyContext),
			})
		}
	}
	return identities
}

func (identities batchIdentities) restore(operations []recordops.BatchOperation) bool {
	if len(operations) != identities.count {
		return len(identities.keyed) == 0
	}
	for _, identity := range identities.keyed {
		create := operations[identity.index].Create
		if create != identity.create || create.ID != identity.id || create.Collection != identity.collection {
			return false
		}
		create.IdempotencyKey = identity.key
		create.IdempotencyContext = slices.Clone(identity.context)
	}
	return true
}
