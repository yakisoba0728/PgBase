package recordops

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/recordaccess"
	"github.com/yakisoba0728/PgBase/internal/recordidentity"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

const (
	defaultHistoryLimit = 25
	// MaximumHistoryLimit bounds one page of a record's change history.
	MaximumHistoryLimit = 100
)

// HistoryRequest reads one record's committed changes, newest first. Before
// continues strictly below a version from an earlier page; zero starts at the
// newest change. Limit zero selects 25.
type HistoryRequest struct {
	Principal  Principal
	RequestID  string
	Collection string
	PublicID   string
	Before     int64
	Limit      int
}

// HistoryActor identifies who committed a change. Name is the administrator
// or user email or the service token name when that actor still exists.
type HistoryActor struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

// HistoryEntry is one committed create, update or delete. It carries the
// names of the fields an update changed, never their values.
type HistoryEntry struct {
	EventID         uuid.UUID    `json:"eventId"`
	Operation       string       `json:"operation"`
	PreviousVersion *int64       `json:"previousVersion,omitempty"`
	Version         int64        `json:"version"`
	ChangedFields   []string     `json:"changedFields"`
	Actor           HistoryActor `json:"actor"`
	RequestID       string       `json:"requestId"`
	CommittedAt     time.Time    `json:"committedAt"`
}

type HistoryPage struct {
	Items []HistoryEntry `json:"items"`
	// NextBefore is passed as Before to read the next, older page.
	NextBefore int64 `json:"nextBefore,omitempty"`
}

// A deleted text ID no longer has an identity row. Its most recent outbox
// receipt still names the internal ID while the outbox retains it.
const historyDeletedIdentityLookup = `SELECT record_id FROM pgbase_meta.record_outbox WHERE collection_id=$1 AND envelope->'publicRecord'->>'id'=$2 ORDER BY created_at DESC LIMIT 1`

// The resource-version unique constraint (collection_id, record_id,
// new_version) serves this lookup and its order.
const historyQuery = `SELECT a.event_id,a.operation,a.previous_version,a.new_version,a.changed_fields,
 a.actor_kind,a.actor_id,a.request_id,a.committed_at,
 CASE a.actor_kind
  WHEN 'administrator' THEN (SELECT email FROM pgbase_meta.admins WHERE id=a.actor_id)
  WHEN 'user' THEN (SELECT email FROM pgbase_meta.users WHERE id=a.actor_id)
  WHEN 'service' THEN (SELECT name FROM pgbase_meta.service_tokens WHERE id=a.actor_id)
 END
 FROM pgbase_meta.record_audit_events a
 WHERE a.collection_id=$1 AND a.record_id=$2 AND a.new_version<$3
 ORDER BY a.new_version DESC LIMIT $4`

// History lists a record's committed changes from the append-only audit
// events. Only administrators may read it. A deleted record keeps its history:
// a UUID ID is read directly, and a text ID is resolved from the outbox while
// the delete event is retained there. An ID with no recorded change returns
// an empty page.
func (s *Service) History(ctx context.Context, request HistoryRequest) (HistoryPage, error) {
	if err := s.validateRequest(ctx, request.Principal, request.RequestID); err != nil {
		return HistoryPage{}, err
	}
	if request.Principal.Kind != PrincipalAdministrator {
		return HistoryPage{}, recordaccess.ErrDenied
	}
	if request.PublicID == "" || request.Before < 0 || request.Limit < 0 || request.Limit > MaximumHistoryLimit {
		return HistoryPage{}, &Error{Code: CodeInvalidRequest}
	}
	limit := request.Limit
	if limit == 0 {
		limit = defaultHistoryLimit
	}
	before := request.Before
	if before == 0 {
		before = math.MaxInt64
	}
	page := HistoryPage{Items: []HistoryEntry{}}
	err := s.readTx(ctx, request.Collection, func(tx pgx.Tx, _ schema.Catalog, collection schema.Collection) error {
		page.Items, page.NextBefore = page.Items[:0], 0
		id, err := s.identities.Resolve(ctx, tx, collection, request.PublicID)
		if errors.Is(err, recordidentity.ErrNotFound) {
			err = tx.QueryRow(ctx, historyDeletedIdentityLookup, collection.ID, request.PublicID).Scan(&id)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
		}
		if err != nil {
			return normalizeIdentityReadError(err)
		}
		rows, err := tx.Query(ctx, historyQuery, collection.ID, id, before, limit+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var entry HistoryEntry
			var actorID uuid.UUID
			var actorName *string
			if err := rows.Scan(&entry.EventID, &entry.Operation, &entry.PreviousVersion, &entry.Version, &entry.ChangedFields,
				&entry.Actor.Kind, &actorID, &entry.RequestID, &entry.CommittedAt, &actorName); err != nil {
				return err
			}
			if len(page.Items) == limit {
				page.NextBefore = page.Items[limit-1].Version
				break
			}
			entry.Actor.ID = actorID.String()
			if actorName != nil {
				entry.Actor.Name = *actorName
			}
			if entry.ChangedFields == nil {
				entry.ChangedFields = []string{}
			}
			entry.CommittedAt = entry.CommittedAt.UTC()
			page.Items = append(page.Items, entry)
		}
		return rows.Err()
	})
	if err != nil {
		return HistoryPage{}, normalizeIdentityReadError(err)
	}
	return page, nil
}
