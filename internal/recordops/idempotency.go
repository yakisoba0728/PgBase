package recordops

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/recordartifact"
)

type outboxEnvelope struct {
	Relations      map[uuid.UUID]recordartifact.RelationSnapshot `json:"relations,omitempty"`
	PublicRecord   map[string]any                                `json:"publicRecord,omitempty"`
	Version        int                                           `json:"version"`
	EventID        uuid.UUID                                     `json:"eventId"`
	CollectionID   uuid.UUID                                     `json:"collectionId"`
	CollectionName string                                        `json:"collectionName"`
	RecordID       uuid.UUID                                     `json:"recordId"`
	Operation      string                                        `json:"operation"`
	RecordVersion  int64                                         `json:"recordVersion"`
	Changes        map[string]any                                `json:"changes,omitempty"`
	Tombstone      bool                                          `json:"tombstone,omitempty"`
}

func findIdempotentCreate(ctx context.Context, tx pgx.Tx, principal Principal, collectionID uuid.UUID,
	keyHash, requestHash []byte,
) (MutationResult, bool, error) {
	var storedHash []byte
	var recordID, eventID uuid.UUID
	var body []byte
	var etag string
	var expiresAt time.Time
	err := tx.QueryRow(ctx, `SELECT request_hash, record_id, event_id, response_body, etag, expires_at
		FROM pgbase_meta.record_idempotency
		WHERE actor_kind = $1 AND actor_id = $2 AND collection_id = $3 AND key_hash = $4`,
		string(principal.Kind), principal.ID, collectionID, keyHash).
		Scan(&storedHash, &recordID, &eventID, &body, &etag, &expiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return MutationResult{}, false, nil
	}
	if err != nil {
		return MutationResult{}, false, err
	}
	var now time.Time
	if err := tx.QueryRow(ctx, "SELECT transaction_timestamp()").Scan(&now); err != nil {
		return MutationResult{}, false, err
	}
	if !expiresAt.After(now) {
		if _, err := tx.Exec(ctx, `DELETE FROM pgbase_meta.record_idempotency
			WHERE actor_kind = $1 AND actor_id = $2 AND collection_id = $3 AND key_hash = $4`,
			string(principal.Kind), principal.ID, collectionID, keyHash); err != nil {
			return MutationResult{}, false, err
		}
		return MutationResult{}, false, nil
	}
	if !bytes.Equal(storedHash, requestHash) {
		return MutationResult{}, false, &Error{Code: CodeIdempotencyConflict}
	}
	data, err := decodeStoredRecord(body)
	if err != nil {
		return MutationResult{}, false, errors.New("decode stored idempotency result")
	}
	publicRecord, _ := data["__pgbase_public_record"].(map[string]any)
	delete(data, "__pgbase_public_record")
	return MutationResult{
		Record:  &Record{Data: data, ETag: etag, Version: 1},
		EventID: eventID, InternalID: recordID, Replayed: true, publicRecord: publicRecord,
	}, true, nil
}

func queueIdempotentCreate(pipeline *writePipeline, principal Principal, collectionID uuid.UUID,
	keyHash, requestHash []byte, recordID, eventID uuid.UUID, body []byte, etag string,
) {
	pipeline.queue(`INSERT INTO pgbase_meta.record_idempotency
		(actor_kind, actor_id, collection_id, key_hash, request_hash, record_id,
		 event_id, response_body, etag, created_at, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9,
			transaction_timestamp(), transaction_timestamp() + $10::interval)`, nil,
		string(principal.Kind), principal.ID, collectionID, keyHash, requestHash,
		recordID, eventID, string(body), etag, "24 hours")
}

func advisoryLockKey(principal Principal, collectionScope, keyHash []byte) int64 {
	digest := recordartifact.Digest("pgbase-idempotency-lock-v1", []byte(principal.Kind), principal.ID[:], collectionScope, keyHash)
	return int64(binary.BigEndian.Uint64(digest[:8]))
}

// createReceipt captures the request before defaults or generated fields are
// applied. Its hash part order is the persisted v1 replay contract.
type createReceipt struct {
	requestHash   [32]byte
	keyHash       []byte
	lock          *int64
	compatibility Compatibility
}

func prepareCreateReceipt(request CreateRequest) (createReceipt, error) {
	canonical, err := canonicalInput(request.Input)
	if err != nil {
		return createReceipt{}, err
	}
	parts := [][]byte{[]byte(request.Collection), canonical}
	if request.ID != uuid.Nil {
		parts = append(parts, request.ID[:])
	}
	if len(request.IdempotencyContext) > 0 {
		parts = append(parts, request.IdempotencyContext)
	}
	receipt := createReceipt{requestHash: recordartifact.Digest("pgbase-create-request-v1", parts...)}
	if request.IdempotencyKey == "" {
		receipt.compatibility = CompatibilityMissingIdempotencyKey
		return receipt, nil
	}
	if !validIdempotencyKey(request.IdempotencyKey) {
		return createReceipt{}, &Error{Code: CodeInvalidIdempotencyKey}
	}
	key := recordartifact.Digest("pgbase-idempotency-key-v1", []byte(request.IdempotencyKey))
	lock := advisoryLockKey(request.Principal, []byte(request.Collection), key[:])
	receipt.keyHash, receipt.lock = key[:], &lock
	return receipt, nil
}
