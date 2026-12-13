// Package schematypes generates client type declarations from a portable
// schema document. The output is deterministic: the same document always
// produces byte-identical source, so generated files can be committed and
// diffed, and a CI check can regenerate them to detect drift.
//
// The generated types describe the wire representation the server actually
// uses, not the PostgreSQL column types: bigint and numeric record values are
// JSON strings, multiple relations are arrays of IDs, file fields are absent
// from record bodies (attachments live behind the file endpoints), and hidden
// fields are absent from user profiles and non-administrator records.
package schematypes

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/yakisoba0728/PgBase/internal/schema"
)

// Language selects the generated source language.
type Language string

const (
	TypeScript Language = "ts"
	Dart       Language = "dart"
)

// ErrUnsupportedLanguage reports a language other than ts or dart.
var ErrUnsupportedLanguage = errors.New("unsupported type generation language")

// ParseLanguage accepts the CLI and HTTP spellings of a language.
func ParseLanguage(value string) (Language, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "ts", "typescript":
		return TypeScript, nil
	case "dart":
		return Dart, nil
	}
	return "", ErrUnsupportedLanguage
}

// FileName is the conventional file name for a generated declaration file.
func (l Language) FileName() string {
	if l == Dart {
		return "pgbase_types.dart"
	}
	return "pgbase-types.ts"
}

// ContentType is the media type used when the declarations are downloaded.
func (l Language) ContentType() string {
	if l == Dart {
		return "text/x-dart; charset=utf-8"
	}
	return "text/plain; charset=utf-8"
}

// Generate renders declarations for every collection, view and auth realm
// profile in document. Collections and realms are sorted by name; fields keep
// their declared order.
func Generate(document schema.SchemaDocument, language Language) ([]byte, error) {
	if document.Format != schema.SchemaDocumentFormat {
		return nil, fmt.Errorf("schema document format %q is not %q", document.Format, schema.SchemaDocumentFormat)
	}
	m, err := buildModel(document)
	if err != nil {
		return nil, err
	}
	switch language {
	case TypeScript:
		return renderTypeScript(m), nil
	case Dart:
		return renderDart(m), nil
	}
	return nil, ErrUnsupportedLanguage
}

// valueKind is the wire shape of one field value.
type valueKind int

const (
	kindBoolean valueKind = iota + 1
	kindInteger
	kindBigInt
	kindNumeric
	kindText
	kindSelect
	kindDate
	kindJSON
	kindMultiSelect
	kindGeoPoint
	kindRelation
	kindRelations
	kindFiles
)

type member struct {
	field  schema.FieldInput
	kind   valueKind
	values []string // literal values of a select or multi-select

	inRecord       bool // present in the response body
	recordOptional bool // the key may be absent from the response
	recordNullable bool // the value may be JSON null

	inInput       bool // accepted by create/register input
	inputOptional bool // may be omitted from input
	inputNullable bool // may be sent as JSON null
}

func (m member) visibilityNote(profile bool) string {
	if !m.field.Hidden {
		return ""
	}
	if profile {
		return " Hidden from profile responses."
	}
	return " Hidden: only administrators receive it."
}

type shapeKind int

const (
	shapeCollection shapeKind = iota + 1
	shapeView
	shapeRealm
)

type shape struct {
	name       string // collection or realm name as the server spells it
	kind       shapeKind
	collection schema.CollectionType
	// recordType/inputType are type names unique across the generated file.
	recordType    string
	inputType     string
	textID        bool
	requireTextID bool
	members       []member
	files         []string // collection file fields, absent from record bodies
}

// title names the shape in doc comments.
func (s shape) title() string {
	if s.readOnly() {
		return "view `" + commentText(s.name) + "`"
	}
	return fmt.Sprintf("%s collection `%s`", s.collection, commentText(s.name))
}

func (s shape) hasField(name string) bool {
	for _, m := range s.members {
		if m.field.Name == name {
			return true
		}
	}
	return false
}

func (s shape) readOnly() bool { return s.kind == shapeView }

type model struct {
	collections []shape
	realms      []shape
}

func buildModel(document schema.SchemaDocument) (model, error) {
	var m model
	collections := append([]schema.SchemaDocumentCollection(nil), document.Collections...)
	sort.SliceStable(collections, func(i, j int) bool { return collections[i].Name < collections[j].Name })
	realms := append([]schema.SchemaDocumentAuthCollection(nil), document.AuthCollections...)
	sort.SliceStable(realms, func(i, j int) bool { return realms[i].Name < realms[j].Name })

	names := newNameSet(reservedTypeNames...)
	seen := map[string]bool{}
	for _, collection := range collections {
		if collection.Name == "" || seen[collection.Name] {
			return model{}, fmt.Errorf("collection name %q is empty or repeated", collection.Name)
		}
		seen[collection.Name] = true
		s := shape{name: collection.Name, kind: shapeCollection, collection: collection.Type}
		if collection.View != nil || collection.Type == schema.CollectionTypeView {
			s.kind = shapeView
		}
		if s.collection == "" {
			s.collection = schema.CollectionTypeBase
			if s.kind == shapeView {
				s.collection = schema.CollectionTypeView
			}
		}
		s.textID = collection.RecordID != nil && collection.RecordID.Kind == schema.RecordIDText
		if s.textID {
			policy, err := schema.NormalizeRecordIDPolicy(collection.RecordID)
			if err != nil {
				return model{}, fmt.Errorf("%s: invalid text record ID policy: %w", collection.Name, err)
			}
			s.requireTextID = policy.AutogeneratePattern == ""
		}
		base := pascalCase(collection.Name)
		s.recordType = names.claim(base + "Record")
		if !s.readOnly() {
			s.inputType = names.claim(base + "Create")
		}
		members, files, err := collectionMembers(collection.Name, collection.Fields, s.readOnly())
		if err != nil {
			return model{}, err
		}
		s.members, s.files = members, files
		m.collections = append(m.collections, s)
	}
	seen = map[string]bool{}
	for _, realm := range realms {
		if realm.Name == "" || seen[realm.Name] {
			return model{}, fmt.Errorf("auth collection name %q is empty or repeated", realm.Name)
		}
		seen[realm.Name] = true
		base := pascalCase(realm.Name)
		s := shape{name: realm.Name, kind: shapeRealm}
		s.recordType = names.claim(base + "Profile")
		s.inputType = names.claim(base + "ProfileInput")
		members, err := realmMembers(realm.Name, realm.Fields)
		if err != nil {
			return model{}, err
		}
		s.members = members
		m.realms = append(m.realms, s)
	}
	return m, nil
}

func classify(owner string, field schema.FieldInput) (valueKind, []string, error) {
	var values []string
	if field.Options != nil {
		values = append(values, field.Options.AllowedValues...)
	}
	switch field.Type {
	case schema.TypeBoolean:
		return kindBoolean, nil, nil
	case schema.TypeInteger:
		return kindInteger, nil, nil
	case schema.TypeBigInt:
		return kindBigInt, nil, nil
	case schema.TypeNumeric:
		return kindNumeric, nil, nil
	case schema.TypeText:
		if len(values) > 0 {
			return kindSelect, values, nil
		}
		return kindText, nil, nil
	case schema.TypeEditor, schema.TypePassword, schema.TypeUUID:
		return kindText, nil, nil
	case schema.TypeTimestampTZ, schema.TypeAutoDate:
		return kindDate, nil, nil
	case schema.TypeJSONB:
		if len(values) > 0 {
			return kindMultiSelect, values, nil
		}
		return kindJSON, nil, nil
	case schema.TypeGeoPoint:
		return kindGeoPoint, nil, nil
	case schema.TypeRelation:
		if field.Relation != nil && field.Relation.Cardinality == schema.RelationMultiple {
			return kindRelations, nil, nil
		}
		return kindRelation, nil, nil
	case schema.TypeFile:
		return kindFiles, nil, nil
	}
	return 0, nil, fmt.Errorf("%s.%s: unsupported field type %q", owner, field.Name, field.Type)
}

func collectionMembers(owner string, fields []schema.FieldInput, readOnly bool) ([]member, []string, error) {
	var members []member
	var files []string
	seen := map[string]bool{}
	for _, field := range fields {
		if field.Name == "" || seen[field.Name] {
			return nil, nil, fmt.Errorf("%s: field name %q is empty or repeated", owner, field.Name)
		}
		seen[field.Name] = true
		kind, values, err := classify(owner, field)
		if err != nil {
			return nil, nil, err
		}
		if kind == kindFiles {
			files = append(files, field.Name)
			continue
		}
		m := member{field: field, kind: kind, values: values, inRecord: true}
		m.recordOptional = field.Hidden
		// A required relation can still project to null when the related
		// record is not visible. Multiple relations always project to arrays.
		m.recordNullable = kind == kindRelation || (!field.Required && kind != kindRelations)
		if !readOnly && field.Type != schema.TypeAutoDate {
			m.inInput = true
			autogenerated := field.Options != nil && field.Options.AutogeneratePattern != ""
			m.inputOptional = !field.Required || len(field.Default) > 0 || autogenerated
			m.inputNullable = !field.Required && inputAcceptsNull(field, kind)
		}
		members = append(members, m)
	}
	return members, files, nil
}

// inputAcceptsNull reports whether the record codec accepts JSON null for a
// non-required field of this kind (see decodeFieldValueMode in
// internal/query/codec.go). Editor, geoPoint, multi-select jsonb and multiple
// relation values reject null with 422, and so does a single relation whose
// minSelect demands a value: those stay omittable but never nullable.
func inputAcceptsNull(field schema.FieldInput, kind valueKind) bool {
	switch kind {
	case kindBoolean, kindInteger, kindBigInt, kindNumeric, kindSelect, kindDate, kindJSON:
		return true
	case kindText:
		return field.Type != schema.TypeEditor
	case kindRelation:
		return field.Relation == nil || field.Relation.MinSelect == nil || *field.Relation.MinSelect == 0
	}
	return false
}

func realmMembers(owner string, fields []schema.FieldInput) ([]member, error) {
	var members []member
	seen := map[string]bool{}
	for _, field := range fields {
		if field.Name == "" || seen[field.Name] {
			return nil, fmt.Errorf("%s: field name %q is empty or repeated", owner, field.Name)
		}
		seen[field.Name] = true
		kind, values, err := classify(owner, field)
		if err != nil {
			return nil, err
		}
		m := member{field: field, kind: kind, values: values}
		// GetProfile and SetProfile strip both hidden and password fields.
		// Signup and profile updates still validate them as input.
		m.inRecord = !field.Hidden && field.Type != schema.TypePassword
		m.recordOptional = !field.Required
		m.recordNullable = kind == kindRelation
		// Signup rejects caller-supplied autodates, so omit them from the shared input.
		m.inInput = field.Type != schema.TypeAutoDate
		m.inputOptional = !field.Required
		members = append(members, m)
	}
	return members, nil
}

// reservedTypeNames are the helper declarations every generated file holds.
var reservedTypeNames = []string{"PgBaseGeoPoint", "Collections", "CollectionName", "AuthRealms", "AuthRealmName"}

type nameSet map[string]bool

func newNameSet(reserved ...string) nameSet {
	set := nameSet{}
	for _, name := range reserved {
		set[name] = true
	}
	return set
}

// claim returns base, or base with the smallest numeric suffix that is still
// free. Callers claim in sorted order, so the result is deterministic.
func (s nameSet) claim(base string) string {
	candidate := base
	for i := 2; s[candidate]; i++ {
		candidate = fmt.Sprintf("%s%d", base, i)
	}
	s[candidate] = true
	return candidate
}

var wordSeparator = regexp.MustCompile(`[^A-Za-z0-9]+`)

func words(name string) []string {
	var result []string
	for _, word := range wordSeparator.Split(name, -1) {
		if word != "" {
			result = append(result, word)
		}
	}
	return result
}

// pascalCase turns blog_posts or my-realm into BlogPosts or MyRealm. A name
// with no usable characters, or one starting with a digit, gains a prefix so
// the result is always a valid identifier in both target languages.
func pascalCase(name string) string {
	var builder strings.Builder
	for _, word := range words(name) {
		builder.WriteString(strings.ToUpper(word[:1]))
		builder.WriteString(word[1:])
	}
	result := builder.String()
	if result == "" || result[0] >= '0' && result[0] <= '9' {
		result = "X" + result
	}
	return result
}

// camelCase turns display_name into displayName.
func camelCase(name string) string {
	var builder strings.Builder
	for i, word := range words(name) {
		if i == 0 {
			builder.WriteString(strings.ToLower(word[:1]))
		} else {
			builder.WriteString(strings.ToUpper(word[:1]))
		}
		builder.WriteString(word[1:])
	}
	result := builder.String()
	if result == "" || result[0] >= '0' && result[0] <= '9' {
		result = "x" + result
	}
	return result
}

// commentText makes free text safe inside a block or line comment.
func commentText(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	return strings.ReplaceAll(text, "*/", "*\\/")
}
