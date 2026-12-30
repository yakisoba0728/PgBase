package userauth

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"regexp"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/identity"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

var DefaultCollectionID = uuid.MustParse("00000000-0000-0000-0000-000000000001")
var authCollectionName = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)

type AuthCollection struct {
	ID                  uuid.UUID
	Name                string
	RegistrationEnabled bool
	ProfileSchema       map[string]string
	Fields              []schema.FieldInput
	Rules               AuthCollectionRules
	RecordID            schema.RecordIDPolicy
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

type AuthCollectionRules struct {
	List   string `json:"list"`
	View   string `json:"view"`
	Create string `json:"create"`
	Update string `json:"update"`
	Delete string `json:"delete"`
	Auth   string `json:"auth"`
	Manage string `json:"manage"`
	nulls  map[string]bool
}

var authRuleNames = []string{"list", "view", "create", "update", "delete", "auth", "manage"}

func (r AuthCollectionRules) MarshalJSON() ([]byte, error) {
	values := map[string]any{"list": r.List, "view": r.View, "create": r.Create, "update": r.Update, "delete": r.Delete, "auth": r.Auth, "manage": r.Manage}
	for name := range r.nulls {
		values[name] = nil
	}
	return json.Marshal(values)
}
func (r *AuthCollectionRules) UnmarshalJSON(raw []byte) error {
	var values map[string]*json.RawMessage
	if json.Unmarshal(raw, &values) != nil {
		return ErrValidation
	}
	*r = AuthCollectionRules{nulls: map[string]bool{}}
	for name, value := range values {
		known := false
		for _, candidate := range authRuleNames {
			if name == candidate {
				known = true
				break
			}
		}
		if !known {
			return ErrValidation
		}
		if value == nil || string(*value) == "null" {
			r.nulls[name] = true
			continue
		}
		var source string
		if json.Unmarshal(*value, &source) != nil {
			return ErrValidation
		}
		switch name {
		case "list":
			r.List = source
		case "view":
			r.View = source
		case "create":
			r.Create = source
		case "update":
			r.Update = source
		case "delete":
			r.Delete = source
		case "auth":
			r.Auth = source
		case "manage":
			r.Manage = source
		}
	}
	return nil
}
func (r AuthCollectionRules) IsNull(name string) bool { return r.nulls != nil && r.nulls[name] }
func (r AuthCollectionRules) databaseValues() []any {
	values := []string{r.List, r.View, r.Create, r.Update, r.Delete, r.Auth, r.Manage}
	out := make([]any, len(values))
	for i, name := range authRuleNames {
		if r.IsNull(name) {
			out[i] = nil
		} else {
			out[i] = values[i]
		}
	}
	return out
}
func applyNullableAuthRules(r *AuthCollectionRules, values [7]*string) {
	r.nulls = map[string]bool{}
	for i, name := range authRuleNames {
		if values[i] == nil {
			r.nulls[name] = true
			continue
		}
		switch name {
		case "list":
			r.List = *values[i]
		case "view":
			r.View = *values[i]
		case "create":
			r.Create = *values[i]
		case "update":
			r.Update = *values[i]
		case "delete":
			r.Delete = *values[i]
		case "auth":
			r.Auth = *values[i]
		case "manage":
			r.Manage = *values[i]
		}
	}
	if len(r.nulls) == 0 {
		r.nulls = nil
	}
}

type CreateAuthCollectionInput struct {
	ID                  uuid.UUID
	Name                string
	RegistrationEnabled bool
	ProfileSchema       map[string]string
	Fields              []schema.FieldInput
	Rules               AuthCollectionRules
	RecordID            *schema.RecordIDPolicy
}

// UpdateAuthCollectionInput keeps the stored fields when both Fields and
// ProfileSchema are nil, and the stored rules when Rules is nil.
type UpdateAuthCollectionInput struct {
	RegistrationEnabled bool
	ProfileSchema       map[string]string
	Fields              []schema.FieldInput
	Rules               *AuthCollectionRules
	RecordID            *schema.RecordIDPolicy
}

func (s *Service) ConfigureDefaultRegistration(enabled bool) { s.defaultRegistration = enabled }

func (s *Service) CreateAuthCollection(ctx context.Context, input CreateAuthCollectionInput) (AuthCollection, error) {
	fields, legacy, ok := normalizeAuthFields(input.Fields, input.ProfileSchema)
	recordID, recordIDErr := schema.NormalizeRecordIDPolicy(input.RecordID)
	if input.ID == uuid.Nil || !authCollectionName.MatchString(input.Name) || !ok || recordIDErr != nil || !ValidateAuthRecordRules(input.Rules, fields) {
		return AuthCollection{}, ErrValidation
	}
	profileRaw, _ := json.Marshal(legacy)
	fieldsRaw, _ := json.Marshal(fields)
	var value AuthCollection
	err := s.pool.InTx(ctx, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if err := validateAuthRelationDefinitions(ctx, tx, input.Name, fields); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('pgbase-auth-collection-limit'))`); err != nil {
			return err
		}
		var count int
		if err := tx.QueryRow(ctx, `select count(*) from pgbase_meta.auth_collections`).Scan(&count); err != nil {
			return err
		}
		if count >= 100 {
			return ErrConflict
		}
		rv := input.Rules.databaseValues()
		recordIDRaw, _ := json.Marshal(recordID)
		row := tx.QueryRow(ctx, `insert into pgbase_meta.auth_collections(id,name,registration_enabled,profile_schema,fields_json,list_rule,view_rule,create_rule,update_rule,delete_rule,auth_rule,manage_rule,record_id,created_at,updated_at) values($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP) returning `+authCollectionColumns, input.ID, input.Name, input.RegistrationEnabled, profileRaw, fieldsRaw, rv[0], rv[1], rv[2], rv[3], rv[4], rv[5], rv[6], recordIDRaw)
		return scanAuthCollection(row, &value)
	})
	if database.Classify(err) == database.KindConflict {
		return AuthCollection{}, ErrConflict
	}
	if err != nil {
		return AuthCollection{}, err
	}
	return value, nil
}

func (s *Service) UpdateAuthCollection(ctx context.Context, id uuid.UUID, input UpdateAuthCollectionInput) (AuthCollection, error) {
	if id == uuid.Nil {
		return AuthCollection{}, ErrValidation
	}
	var value AuthCollection
	err := s.pool.InTx(ctx, pgx.TxOptions{}, func(tx pgx.Tx) (err error) {
		value, err = updateAuthCollectionTx(ctx, tx, id, input)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return AuthCollection{}, ErrNotFound
	}
	if err != nil {
		return AuthCollection{}, err
	}
	return value, nil
}

// SyncAuthCollectionFields applies a schema-designer field change of the auth
// catalog collection `name` to its realm inside the schema apply transaction:
// `removed` fields are dropped and `upserts` replace or append by name. Fields
// only the realm declares are kept. A missing realm is left alone.
func (s *Service) SyncAuthCollectionFields(ctx context.Context, tx pgx.Tx, name string, removed []string, upserts []schema.FieldInput) error {
	var current AuthCollection
	if err := scanAuthCollection(tx.QueryRow(ctx, `select `+authCollectionColumns+` from pgbase_meta.auth_collections where name=$1 for update`, name), &current); errors.Is(err, pgx.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	pending := make(map[string]schema.FieldInput, len(upserts))
	for _, field := range upserts {
		pending[field.Name] = field
	}
	fields := make([]schema.FieldInput, 0, len(current.Fields)+len(upserts))
	for _, field := range current.Fields {
		if slices.Contains(removed, field.Name) {
			continue
		}
		if replacement, ok := pending[field.Name]; ok {
			field = replacement
			delete(pending, field.Name)
		}
		fields = append(fields, field)
	}
	for _, field := range upserts {
		if _, ok := pending[field.Name]; ok {
			fields = append(fields, field)
		}
	}
	// Dropping a designer field drops its values, as the catalog drops the column.
	if len(removed) > 0 {
		if _, err := tx.Exec(ctx, `update pgbase_meta.user_auth_profiles p set attributes=p.attributes-$2::text[] from pgbase_meta.users u where p.user_id=u.id and u.auth_collection_id=$1 and p.attributes ?| $2::text[]`, current.ID, removed); err != nil {
			return err
		}
	}
	_, err := updateAuthCollectionTx(ctx, tx, current.ID, UpdateAuthCollectionInput{RegistrationEnabled: current.RegistrationEnabled, Fields: fields})
	if errors.Is(err, ErrValidation) {
		return &schema.ValidationError{Details: []schema.ValidationDetail{{Field: "fields", Code: "invalid_auth_fields"}}}
	}
	if errors.Is(err, ErrConflict) {
		return &schema.ValidationError{Details: []schema.ValidationDetail{{Field: "fields", Code: "auth_profiles_incompatible"}}}
	}
	return err
}

// updateAuthCollectionTx locks the realm row first, so omitted fields and
// rules are taken from the stored row in the same transaction: a partial
// update (e.g. the registration toggle) cannot undo a concurrent field change.
func updateAuthCollectionTx(ctx context.Context, tx pgx.Tx, id uuid.UUID, input UpdateAuthCollectionInput) (AuthCollection, error) {
	var value AuthCollection
	var stored AuthCollection
	if err := scanAuthCollection(tx.QueryRow(ctx, `select `+authCollectionColumns+` from pgbase_meta.auth_collections where id=$1 for update`, id), &stored); errors.Is(err, pgx.ErrNoRows) {
		return value, ErrNotFound
	} else if err != nil {
		return value, err
	}
	if input.Fields == nil && input.ProfileSchema == nil {
		input.Fields = stored.Fields
	}
	if input.Rules == nil {
		input.Rules = &stored.Rules
	}
	fields, legacy, ok := normalizeAuthFields(input.Fields, input.ProfileSchema)
	if !ok || !ValidateAuthRecordRules(*input.Rules, fields) {
		return value, ErrValidation
	}
	profileRaw, _ := json.Marshal(legacy)
	fieldsRaw, _ := json.Marshal(fields)
	err := func() error {
		if err := validateAuthRelationDefinitions(ctx, tx, "", fields); err != nil {
			return err
		}
		if input.RecordID != nil {
			requested, err := schema.NormalizeRecordIDPolicy(input.RecordID)
			if err != nil || requested != stored.RecordID {
				return ErrConflict
			}
		}
		var identityFields []string
		if err := tx.QueryRow(ctx, `select identity_fields from pgbase_meta.auth_collection_policies where auth_collection_id=$1`, id).Scan(&identityFields); errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return err
		}
		if !identityFieldsMatchAuthSchema(identityFields, fields) {
			return ErrValidation
		}
		// A file field that is dropped (or no longer a file field) drops its users'
		// files, as the catalog drops a removed field's files; the delete trigger
		// queues their objects. Left behind they would leak, and come back if a
		// file field took the name again.
		if dropped := droppedAuthFileFields(stored.Fields, fields); len(dropped) > 0 {
			if _, err := tx.Exec(ctx, `delete from pgbase_meta.record_files where auth_collection_id=$1 and field_name=any($2::text[])`, id, dropped); err != nil {
				return err
			}
		}
		if !reflect.DeepEqual(fields, stored.Fields) {
			rows, err := tx.Query(ctx, `select p.attributes from pgbase_meta.user_auth_profiles p join pgbase_meta.users u on u.id=p.user_id where u.auth_collection_id=$1 for update of p`, id)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var profileRaw []byte
				var profile map[string]any
				if rows.Scan(&profileRaw) != nil || decodeAuthProfile(profileRaw, &profile) != nil || !validateTypedProfile(profile, fields, true) {
					return ErrConflict
				}
			}
			if rows.Err() != nil {
				return rows.Err()
			}
		}
		rv := input.Rules.databaseValues()
		row := tx.QueryRow(ctx, `update pgbase_meta.auth_collections set registration_enabled=$2,profile_schema=$3,fields_json=$4,list_rule=$5,view_rule=$6,create_rule=$7,update_rule=$8,delete_rule=$9,auth_rule=$10,manage_rule=$11,updated_at=CURRENT_TIMESTAMP where id=$1 returning `+authCollectionColumns, id, input.RegistrationEnabled, profileRaw, fieldsRaw, rv[0], rv[1], rv[2], rv[3], rv[4], rv[5], rv[6])
		return scanAuthCollection(row, &value)
	}()
	return value, err
}

func (s *Service) DeleteAuthCollection(ctx context.Context, id uuid.UUID) error {
	if id == uuid.Nil {
		return ErrValidation
	}
	if id == DefaultCollectionID {
		return ErrConflict
	}
	// A realm paired with an auth catalog collection is deleted together with
	// it through the schema; deleting only the realm would orphan the catalog.
	// Other realms' relation fields that target it would dangle, so they keep it.
	tag, err := s.pool.Exec(ctx, `delete from pgbase_meta.auth_collections a where id=$1 and not exists(select 1 from pgbase_meta.collections c where c.name=a.name and c.collection_type='auth') and not exists(select 1 from pgbase_meta.auth_collections o, jsonb_array_elements(o.fields_json) f where o.id<>a.id and f->'relation'->>'targetCollection'=a.name)`, id)
	if isAuthCollectionDeleteConflict(err) {
		return fieldError(ErrConflict, "id", "has_users")
	}
	if err == nil && tag.RowsAffected() == 0 {
		var paired bool
		if err = s.pool.QueryRow(ctx, `select exists(select 1 from pgbase_meta.collections c where c.name=a.name and c.collection_type='auth') from pgbase_meta.auth_collections a where id=$1`, id).Scan(&paired); errors.Is(err, pgx.ErrNoRows) {
			err = nil
		} else if err == nil && paired {
			return fieldError(ErrConflict, "id", "managed_by_schema")
		} else if err == nil {
			return fieldError(ErrConflict, "id", "collection_referenced")
		}
	}
	if database.Classify(err) == database.KindConflict {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrNotFound
	}
	return nil
}

func isAuthCollectionDeleteConflict(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "23503" || pgErr.Code == "23001")
}

func (s *Service) ListAuthCollections(ctx context.Context) ([]AuthCollection, error) {
	rows, err := s.pool.Query(ctx, `select `+authCollectionColumns+` from pgbase_meta.auth_collections order by name limit 100`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	values := make([]AuthCollection, 0)
	for rows.Next() {
		var v AuthCollection
		if err := scanAuthCollection(rows, &v); err != nil {
			return nil, err
		}
		values = append(values, v)
	}
	return values, rows.Err()
}

func (s *Service) GetAuthCollection(ctx context.Context, name string) (AuthCollection, error) {
	if !authCollectionName.MatchString(name) {
		return AuthCollection{}, ErrValidation
	}
	var v AuthCollection
	err := scanAuthCollection(s.pool.QueryRow(ctx, `select `+authCollectionColumns+` from pgbase_meta.auth_collections where name=$1`, name), &v)
	if errors.Is(err, pgx.ErrNoRows) {
		return AuthCollection{}, ErrNotFound
	}
	if err != nil {
		return AuthCollection{}, err
	}
	return v, nil
}

const authCollectionColumns = `id,name,registration_enabled,profile_schema,fields_json,list_rule,view_rule,create_rule,update_rule,delete_rule,auth_rule,manage_rule,record_id,created_at,updated_at`

type rowScanner interface{ Scan(...any) error }

func scanAuthCollection(row rowScanner, value *AuthCollection) error {
	var profileRaw, fieldsRaw, recordIDRaw []byte
	var rules [7]*string
	if err := row.Scan(&value.ID, &value.Name, &value.RegistrationEnabled, &profileRaw, &fieldsRaw, &rules[0], &rules[1], &rules[2], &rules[3], &rules[4], &rules[5], &rules[6], &recordIDRaw, &value.CreatedAt, &value.UpdatedAt); err != nil {
		return err
	}
	applyNullableAuthRules(&value.Rules, rules)
	if json.Unmarshal(profileRaw, &value.ProfileSchema) != nil || json.Unmarshal(fieldsRaw, &value.Fields) != nil || json.Unmarshal(recordIDRaw, &value.RecordID) != nil {
		return errors.New("invalid stored auth collection")
	}
	return nil
}

func (s *Service) SetProfile(ctx context.Context, userID uuid.UUID, attributes map[string]any) (map[string]any, error) {
	if userID == uuid.Nil || len(attributes) > 64 {
		return nil, ErrValidation
	}
	var public map[string]any
	err := s.pool.InTx(ctx, pgx.TxOptions{}, func(tx pgx.Tx) error {
		// Response relation policy can read base collection metadata. Acquire
		// the schema fence before user/auth collection locks, as DDL does.
		if _, err := schema.NewStore(tx).PinnedSchemaVersion(ctx); err != nil {
			return err
		}

		var fieldsRaw []byte
		var updateRule *string
		var existingRaw []byte
		var current AuthRecord
		if err := tx.QueryRow(ctx, `select u.id,u.auth_collection_id,u.email,u.email_visibility,u.verified,u.active,u.created_at,u.updated_at,c.fields_json,c.update_rule,coalesce(p.attributes,'{}') from pgbase_meta.users u join pgbase_meta.auth_collections c on c.id=u.auth_collection_id left join pgbase_meta.user_auth_profiles p on p.user_id=u.id where u.id=$1 and u.active for update of u`, userID).Scan(&current.ID, &current.AuthCollectionID, &current.Email, &current.EmailVisibility, &current.Verified, &current.Active, &current.CreatedAt, &current.UpdatedAt, &fieldsRaw, &updateRule, &existingRaw); errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `select fields_json,update_rule from pgbase_meta.auth_collections where id=$1 for share`, current.AuthCollectionID).Scan(&fieldsRaw, &updateRule); err != nil {
			return err
		}

		var fields []schema.FieldInput
		if json.Unmarshal(fieldsRaw, &fields) != nil || decodeAuthProfile(existingRaw, &current.Fields) != nil {
			return ErrValidation
		}
		if updateRule == nil {
			return ErrValidation
		}
		request := make(map[string]any, len(attributes))
		for name, value := range attributes {
			request[name] = value
		}
		allowed, err := EvaluateAuthRecordRuleInTx(ctx, tx, current.AuthCollectionID, *updateRule, AuthRuleContext{Principal: identity.Subject{Kind: identity.User, ID: userID}, Current: current, Request: request})
		if err != nil {
			return err
		}
		if !allowed {
			return ErrValidation
		}
		if err := s.resolveAuthRelationIdentities(ctx, tx, attributes, fields); err != nil {
			return err
		}
		changes, err := prepareAuthPasswordFields(fields, attributes, false, s.customPasswordHasher(ctx))
		if err != nil {
			return err
		}
		merged := map[string]any{}
		if decodeAuthProfile(existingRaw, &merged) != nil {
			return ErrValidation
		}
		for name, value := range changes {
			if value == nil {
				delete(merged, name)
			} else {
				merged[name] = value
			}
		}
		merged = applyAuthAutoDates(merged, fields, false, time.Now())
		if !validateTypedProfile(merged, fields, true) {
			return ErrValidation
		}
		if err := validateAuthRelationTargets(ctx, tx, userID, merged, fields); err != nil {
			return err
		}
		var collectionID uuid.UUID
		if err := tx.QueryRow(ctx, `select auth_collection_id from pgbase_meta.users where id=$1 for share`, userID).Scan(&collectionID); err != nil {
			return err
		}
		policy, err := readAuthPolicy(ctx, tx, collectionID)
		if err != nil {
			return err
		}
		if err := validateAuthIdentityUnique(ctx, tx, collectionID, userID, merged, "", policy.IdentityFields); err != nil {
			return err
		}
		raw, marshalErr := json.Marshal(merged)
		if marshalErr != nil {
			return ErrValidation
		}
		if _, err := tx.Exec(ctx, `insert into pgbase_meta.user_auth_profiles(user_id,attributes,updated_at) values($1,$2,CURRENT_TIMESTAMP) on conflict(user_id) do update set attributes=excluded.attributes,updated_at=excluded.updated_at`, userID, raw); err != nil {
			return err
		}
		public = visibleAuthRecord(AuthRecord{Fields: publicAuthFields(merged, fields)}, fields).Fields
		if err := s.projectAuthorizedAuthRelationDocuments(ctx, tx, []map[string]any{public}, fields, authRecordPrincipal(userID)); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return public, nil
}

const (
	authPolicyColumns = `password_enabled,minimum_password_bytes,maximum_password_bytes,password_pattern,identity_fields,
        mfa_enabled,mfa_duration_seconds,mfa_rule,otp_enabled,otp_duration_seconds,otp_max_attempts`
	authPolicyWithETagQuery = `select ` + authPolicyColumns + `,` + policyETag + ` from pgbase_meta.auth_collection_policies p where auth_collection_id=$1`
)

func scanAuthPolicy(row pgx.Row, p *AuthPolicy, trailing ...any) error {
	return row.Scan(append([]any{
		&p.PasswordEnabled, &p.MinimumPasswordBytes, &p.MaximumPasswordBytes, &p.PasswordPattern, &p.IdentityFields,
		&p.MFAEnabled, &p.MFADurationSeconds, &p.MFARule, &p.OTPEnabled, &p.OTPDurationSeconds, &p.OTPMaxAttempts,
	}, trailing...)...)
}

func (s *Service) authPolicy(ctx context.Context, collectionID uuid.UUID) (AuthPolicy, error) {
	return readAuthPolicy(ctx, s.pool, collectionID)
}

func readAuthPolicy(ctx context.Context, db database.DBTX, collectionID uuid.UUID) (AuthPolicy, error) {
	var p AuthPolicy
	err := scanAuthPolicy(db.QueryRow(ctx, `select `+authPolicyColumns+` from pgbase_meta.auth_collection_policies where auth_collection_id=$1`, collectionID), &p)
	return p, err
}

// Acquire policy before user locks, matching policy-transition lock order.
func lockedAuthPolicyTx(ctx context.Context, tx pgx.Tx, collectionID uuid.UUID) (AuthPolicy, error) {
	if _, err := tx.Exec(ctx, `select 1 from pgbase_meta.auth_collection_policies where auth_collection_id=$1 for share`, collectionID); err != nil {
		return AuthPolicy{}, err
	}
	return readAuthPolicy(ctx, tx, collectionID)
}

func (s *Service) GetProfile(ctx context.Context, userID uuid.UUID) (map[string]any, error) {
	if userID == uuid.Nil {
		return nil, ErrValidation
	}
	var value map[string]any
	// Retry serialization failures from FOR SHARE locks taken in this snapshot.
	// Reset value each attempt because decoding merges into an existing map.
	err := database.Retry(ctx, func() error {
		value = nil
		return s.pool.InTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
			var raw, fieldsRaw []byte
			err := tx.QueryRow(ctx, `select coalesce(p.attributes,'{}'),c.fields_json from pgbase_meta.users u join pgbase_meta.auth_collections c on c.id=u.auth_collection_id left join pgbase_meta.user_auth_profiles p on p.user_id=u.id where u.id=$1`, userID).Scan(&raw, &fieldsRaw)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			if err != nil {
				return err
			}
			var fields []schema.FieldInput
			if decodeAuthProfile(raw, &value) != nil || json.Unmarshal(fieldsRaw, &fields) != nil {
				return errors.New("invalid stored auth profile")
			}
			value = visibleAuthRecord(AuthRecord{Fields: publicAuthFields(value, fields)}, fields).Fields
			return s.projectAuthorizedAuthRelationDocuments(ctx, tx, []map[string]any{value}, fields, authRecordPrincipal(userID))
		})
	}, nil)
	return value, err
}

// droppedAuthFileFields names the stored file fields that next no longer
// declares as file fields.
func droppedAuthFileFields(stored, next []schema.FieldInput) []string {
	kept := make(map[string]bool, len(next))
	for _, field := range next {
		if field.Type == schema.TypeFile {
			kept[field.Name] = true
		}
	}
	dropped := []string{}
	for _, field := range stored {
		if field.Type == schema.TypeFile && !kept[field.Name] {
			dropped = append(dropped, field.Name)
		}
	}
	return dropped
}
