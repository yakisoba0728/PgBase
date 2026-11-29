//go:build integration

package schema

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
)

// An auth collection's user files are owned by its realm, so a designer change
// of a file field reaches them through the realm, not the catalog collection.
func TestDesignerFileFieldChangeReachesAuthUserFiles(t *testing.T) {
	pool, service, admin := newSchemaServiceTest(t)
	service.SetAuthExecutablePolicyValidator(authExecutableValidator{})
	ctx := context.Background()
	value := service.Scaffolds().Auth
	value.Collection.Name, value.AuthCollection.Name = "file_auth", "file_auth"
	avatar := FieldInput{Name: "avatar", Type: TypeFile, Options: &FieldOptions{MaxSelect: intPointer(2)}}
	value.Collection.Fields = append(value.Collection.Fields, avatar)
	value.AuthCollection.Fields = []FieldInput{avatar}
	document := SchemaDocument{Format: SchemaDocumentFormat, Collections: []SchemaDocumentCollection{value.Collection}, AuthCollections: []SchemaDocumentAuthCollection{value.AuthCollection}}
	imported, err := service.PreviewSchemaImport(ctx, document)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = service.ApplySchemaImport(ctx, SchemaImportIntent{Document: document, BaseVersion: imported.BaseVersion, Checksum: imported.Checksum, Actor: admin, OperationID: uuid.New(), IdempotencyKey: "file-auth-import-0001"}); err != nil {
		t.Fatal(err)
	}
	var realm uuid.UUID
	if err = pool.QueryRow(ctx, `select id from pgbase_meta.auth_collections where name='file_auth'`).Scan(&realm); err != nil {
		t.Fatal(err)
	}
	user := uuid.New()
	if _, err = pool.Exec(ctx, `insert into pgbase_meta.users(id,auth_collection_id,email,password_hash,active,created_at,updated_at) values($1,$2,'file@example.test','fixture',true,now(),now())`, user, realm); err != nil {
		t.Fatal(err)
	}
	file := uuid.New()
	if _, err = pool.Exec(ctx, `insert into pgbase_meta.record_files(id,auth_collection_id,auth_user_id,field_name,filename,content_type,size_bytes,sha256,object_key,status,created_at,ready_at) values($1,$2,$3,'avatar','a.txt','text/plain',4096,decode(repeat('ab',32),'hex'),'objects/'||gen_random_uuid(),'ready',now(),now())`, file, realm, user); err != nil {
		t.Fatal(err)
	}
	update := func(edit func(*FieldInput)) (Change, error) {
		catalog, err := service.Catalog(ctx)
		if err != nil {
			t.Fatal(err)
		}
		inputs := []FieldInput{}
		for _, field := range catalog.Collections["file_auth"].Fields {
			id, system := field.ID, field.System
			input := FieldInput{ID: &id, Name: field.Name, Type: field.Type, Required: field.Required, Unique: field.Unique, Indexed: field.Indexed, Hidden: field.Hidden, System: &system, Options: cloneFieldOptionsPointer(field.Options)}
			if field.Type == TypeFile {
				edit(&input)
			}
			inputs = append(inputs, input)
		}
		change := NewUpdateChange(UpdateCollectionInput{Name: "file_auth", Fields: inputs})
		plan, err := service.Preview(ctx, change)
		if err != nil {
			return change, err
		}
		_, err = service.Apply(ctx, LegacyApply(change, plan, admin))
		return change, err
	}

	// Option changes are checked against the users' stored files too.
	if _, err = update(func(field *FieldInput) {
		limit := int64(1024)
		field.Options.MaxFileSize = &limit
	}); !errors.Is(err, ErrDataConstraint) {
		t.Fatalf("shrinking maxFileSize below a user's file = %v", err)
	}

	if _, err = update(func(field *FieldInput) { field.Name = "photo" }); err != nil {
		t.Fatal(err)
	}
	var fieldName string
	if err = pool.QueryRow(ctx, `select field_name from pgbase_meta.record_files where id=$1`, file).Scan(&fieldName); err != nil || fieldName != "photo" {
		t.Fatalf("user file after rename = %q, %v", fieldName, err)
	}
}
