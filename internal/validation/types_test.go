package validation

import (
	"errors"
	"testing"
)

func TestJoinedValidationErrorsExposeDetailsOnlyThroughTypedError(t *testing.T) {
	category := errors.New("invalid settings")
	rejected := &Error{Details: []Detail{
		{Field: "endpoint", Code: "invalid"},
		{Field: "endpoint", Code: "unsupported"},
	}}
	err := errors.Join(category, rejected)
	var detail *Error
	if !errors.Is(err, category) || !errors.As(err, &detail) || detail != rejected {
		t.Fatal("joined error lost the category or field details")
	}
	if detail.Error() != "validation failed" || len(detail.Details) != 2 || detail.Details[1].Code != "unsupported" {
		t.Fatalf("error=%q details=%+v", detail.Error(), detail.Details)
	}
}
