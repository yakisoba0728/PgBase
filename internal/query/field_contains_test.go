package query

import (
	"bytes"
	"strings"
	"testing"

	"github.com/yakisoba0728/PgBase/internal/cursor"
	"github.com/yakisoba0728/PgBase/internal/schema"
)

// Native field-to-field `~` is the documented literal substring test: the
// other field's '%', '_' and '\' are ordinary characters. PocketBase
// compatibility keeps PocketBase's LIKE pattern, and the two never share a
// cursor binding.
func TestFieldToFieldContainsIsLiteralOutsidePocketBaseCompatibility(t *testing.T) {
	t.Parallel()

	collection := fieldCursorCollection()
	collection.TableName = "fields"
	codec := cursor.NewCodec([]byte("0123456789abcdef0123456789abcdef"))
	compile := func(expression string, compat bool) (string, []byte) {
		t.Helper()
		node := mustParseFilter(t, expression)
		if compat {
			node = usePercentWildcards(node)
		}
		plan, err := compileRelationListPlan(schema.Catalog{}, collection, node, effectiveSortKeys(nil))
		if err != nil {
			t.Fatal(err)
		}
		statement, err := plannedRootPlan(node, plan).pageStatement(nil, 10)
		if err != nil {
			t.Fatal(err)
		}
		fingerprint, err := cursorV5QueryFingerprint(codec, plan.filter)
		if err != nil {
			t.Fatal(err)
		}
		return statement.SQL, fingerprint
	}
	for _, test := range []struct {
		expression, native, compat string
	}{
		{`label ~ expected`, `(strpos("label", "expected") > 0)`, `("label" LIKE ('%' || "expected" || '%') ESCAPE '\')`},
		{`label !~ expected`, `(NOT (strpos("label", "expected") > 0))`, `(NOT ("label" LIKE ('%' || "expected" || '%') ESCAPE '\'))`},
	} {
		native, nativeFingerprint := compile(test.expression, false)
		compat, compatFingerprint := compile(test.expression, true)
		if !strings.Contains(native, " WHERE "+test.native+" ") {
			t.Fatalf("%s native SQL = %s, want %s", test.expression, native, test.native)
		}
		if !strings.Contains(compat, " WHERE "+test.compat+" ") {
			t.Fatalf("%s compat SQL = %s, want %s", test.expression, compat, test.compat)
		}
		if bytes.Equal(nativeFingerprint, compatFingerprint) {
			t.Fatalf("%s: native and PocketBase contains share a cursor binding", test.expression)
		}
	}
	// Non-contains field comparisons keep one binding in both modes.
	_, nativeEqual := compile(`label = expected`, false)
	_, compatEqual := compile(`label = expected`, true)
	if !bytes.Equal(nativeEqual, compatEqual) {
		t.Fatal("field equality binding changed with PocketBase compatibility")
	}
}
