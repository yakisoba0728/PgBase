// Package recordartifact owns the durable revision and validator material used
// by both record reads and mutations.
package recordartifact

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

const codecVersion = 1

type Record struct {
	Data    map[string]any `json:"data"`
	ETag    string         `json:"-"`
	Version int64          `json:"-"`
}

func ReadRevision(ctx context.Context, tx pgx.Tx, collectionID, recordID uuid.UUID) (int64, []byte, bool, error) {
	var version int64
	var validator []byte
	err := tx.QueryRow(ctx, `SELECT version, validator FROM pgbase_meta.record_revisions
		WHERE collection_id = $1 AND record_id = $2`, collectionID, recordID).Scan(&version, &validator)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil, false, nil
	}
	if err != nil {
		return 0, nil, false, err
	}
	return RevisionFromColumns(&version, validator)
}

// RevisionFromColumns interprets record_revisions columns that a caller read
// in its own statement (for example a LEFT JOIN or scalar subquery beside the
// record row). A nil version means no revision row, exactly as ReadRevision
// reports pgx.ErrNoRows; a present row is validated identically.
func RevisionFromColumns(version *int64, validator []byte) (int64, []byte, bool, error) {
	if version == nil {
		return 0, nil, false, nil
	}
	if *version < 1 || len(validator) != 32 {
		return 0, nil, false, errors.New("invalid record revision state")
	}
	return *version, validator, true, nil
}

// Field order and JSON keys below are part of the v1 validator format.
// Only the logical relation contract contributes to the schema digest.
type digestRelation struct {
	TargetCollectionID uuid.UUID                   `json:"targetCollectionId"`
	Cardinality        schema.RelationCardinality  `json:"cardinality"`
	MinSelect          int                         `json:"minSelect"`
	MaxSelect          int                         `json:"maxSelect"`
	OnDelete           schema.RelationDeleteAction `json:"onDelete"`
	ValueCodecVersion  int                         `json:"valueCodecVersion"`
}

type digestField struct {
	ID       uuid.UUID        `json:"id"`
	Name     string           `json:"name"`
	Type     schema.FieldType `json:"type"`
	Ordinal  int              `json:"ordinal"`
	Required bool             `json:"required"`
	Unique   bool             `json:"unique"`
	Indexed  bool             `json:"indexed"`
	Default  json.RawMessage  `json:"default,omitempty"`
	Relation *digestRelation  `json:"relation,omitempty"`
}

func schemaDigestField(field *schema.Field) (digestField, error) {
	if (field.Type == schema.TypeRelation) != (field.Relation != nil) {
		return digestField{}, errors.New("encode schema digest: invalid relation")
	}
	result := digestField{
		ID: field.ID, Name: field.Name, Type: field.Type, Ordinal: field.Ordinal,
		Required: field.Required, Unique: field.Unique, Indexed: field.Indexed,
	}
	if relation := field.Relation; relation != nil {
		result.Relation = &digestRelation{
			TargetCollectionID: relation.TargetCollectionID,
			Cardinality:        relation.Cardinality,
			MinSelect:          relation.MinSelect,
			MaxSelect:          relation.MaxSelect,
			OnDelete:           relation.OnDelete,
			ValueCodecVersion:  relation.ValueCodecVersion,
		}
	}
	if len(field.Default) > 0 {
		canonical, err := CanonicalJSON(field.Default)
		if err != nil {
			return digestField{}, errors.New("encode schema digest: invalid default")
		}
		result.Default = canonical
	}
	return result, nil
}

func SchemaDigest(collection schema.Collection) ([32]byte, error) {
	// Order references rather than copying or reordering the catalog fields.
	fields := make([]*schema.Field, len(collection.Fields))
	for index := range collection.Fields {
		fields[index] = &collection.Fields[index]
	}
	slices.SortFunc(fields, func(left, right *schema.Field) int {
		if order := cmp.Compare(left.Ordinal, right.Ordinal); order != 0 {
			return order
		}
		return bytes.Compare(left.ID[:], right.ID[:])
	})
	encodedFields := make([]digestField, len(fields))
	for index, field := range fields {
		encoded, err := schemaDigestField(field)
		if err != nil {
			return [32]byte{}, err
		}
		encodedFields[index] = encoded
	}
	payload, err := json.Marshal(struct {
		CodecVersion int           `json:"codecVersion"`
		Fields       []digestField `json:"fields"`
	}{CodecVersion: codecVersion, Fields: encodedFields})
	if err != nil {
		return [32]byte{}, fmt.Errorf("encode schema digest: %w", err)
	}
	return Digest("pgbase-schema-v1", payload), nil
}

func ETag(
	collectionID, recordID uuid.UUID,
	schemaDigest [32]byte,
	record map[string]any,
	validator []byte,
	revisionPresent bool,
) (string, error) {
	if revisionPresent {
		return RevisionETag(collectionID, recordID, schemaDigest, validator), nil
	}
	body, err := CanonicalRecord(record)
	if err != nil {
		return "", err
	}
	digest := Digest("pgbase-record-etag-legacy-v1", collectionID[:], recordID[:], schemaDigest[:], body)
	return `"pgb0.` + base64.RawURLEncoding.EncodeToString(digest[:]) + `"`, nil
}

func RevisionETag(collectionID, recordID uuid.UUID, schemaDigest [32]byte, validator []byte) string {
	digest := Digest("pgbase-record-etag-v1", collectionID[:], recordID[:], validator, schemaDigest[:])
	return `"pgb1.` + base64.RawURLEncoding.EncodeToString(digest[:]) + `"`
}

func CanonicalRecord(record map[string]any) ([]byte, error) {
	encoded, err := json.Marshal(record)
	if err != nil {
		return nil, fmt.Errorf("encode canonical record: %w", err)
	}
	return encoded, nil
}

func CanonicalJSON(raw []byte) ([]byte, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return nil, errors.New("multiple JSON values")
		}
		return nil, err
	}
	return json.Marshal(value)
}

func Digest(domain string, parts ...[]byte) [32]byte {
	hash := sha256.New()
	writeDigestPart(hash, []byte(domain))
	for _, part := range parts {
		writeDigestPart(hash, part)
	}
	var digest [32]byte
	copy(digest[:], hash.Sum(nil))
	return digest
}

func writeDigestPart(destination io.Writer, part []byte) {
	var size [8]byte
	binary.BigEndian.PutUint64(size[:], uint64(len(part)))
	_, _ = destination.Write(size[:])
	_, _ = destination.Write(part)
}
