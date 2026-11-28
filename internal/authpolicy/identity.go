package authpolicy

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// IdentityValuesAmbiguous reports whether existing accounts of an auth
// collection would make a password-login identifier match more than one
// account under identityFields: two users sharing a value in any of the custom
// identity fields (the same or different ones), or, with "email" among them, a
// custom value that equals another user's email as login normalizes it.
// Password login tries the identity fields in order and checks the password
// against the first match only, so every identity change, through the auth
// policy or a schema import, must pass this check before it is stored. Writes
// to accounts keep the stored identity fields unambiguous afterwards.
func IdentityValuesAmbiguous(ctx context.Context, tx pgx.Tx, collectionID uuid.UUID, identityFields []string) (bool, error) {
	custom := make([]string, 0, len(identityFields))
	emailIdentity := false
	for _, field := range identityFields {
		if field == "email" {
			emailIdentity = true
		} else {
			custom = append(custom, field)
		}
	}
	if len(custom) == 0 {
		return false, nil
	}
	var duplicate bool
	err := tx.QueryRow(ctx, `with identity_values as (
			select p.user_id,p.attributes ->> f.name as value
			from pgbase_meta.user_auth_profiles p
			join pgbase_meta.users u on u.id=p.user_id
			cross join unnest($2::text[]) f(name)
			where u.auth_collection_id=$1 and coalesce(p.attributes ->> f.name,'')<>''
		)
		select exists(select 1 from identity_values group by value having count(distinct user_id)>1)
			or ($3 and exists(select 1 from identity_values v join pgbase_meta.users u on u.auth_collection_id=$1 and u.email=lower(btrim(v.value)) and u.id<>v.user_id))`, collectionID, custom, emailIdentity).Scan(&duplicate)
	return duplicate, err
}
