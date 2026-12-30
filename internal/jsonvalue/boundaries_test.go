package jsonvalue

import (
	"bytes"
	"strings"
	"testing"
)

func TestNumberLimitsAgreeAcrossDirectAndNestedValues(t *testing.T) {
	longFraction := "0." + strings.Repeat("0", 16383) + "1"
	for _, tc := range []struct {
		number string
		valid  bool
	}{
		{"-0.001E+131074", true},
		{"0.001e131075", false},
		{"-0.000e131075", true},
		{"12e131070", true},
		{"12e131071", false},
		{"1.2300e-16379", true},
		{"1.2300e-16380", false},
		{"0e-16384", false},
		{"0e+147455", true},
		{"0e+147456", false},
		{longFraction + "e1", true},
		{longFraction, false},
		{"1e99999999999999999999", false},
	} {
		raw := []byte("{\"n\":[" + tc.number + "]}")
		canonical, err := Canonical(raw)
		if direct, nested := ValidPostgresNumber(tc.number), Valid(raw); direct != tc.valid || nested != tc.valid || (err == nil) != tc.valid {
			t.Errorf("number %.32s direct=%t nested=%t error=%v, want %t", tc.number, direct, nested, err, tc.valid)
		}
		if tc.valid && !bytes.Equal(raw, canonical) {
			t.Errorf("number %.32s changed during canonicalization", tc.number)
		}
		if !tc.valid && err != ErrInvalid {
			t.Errorf("invalid number returned %v", err)
		}
	}
}

func TestStringEscapesAndObjectKeysUseTheSameUnicodePolicy(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"\"\\ud800\\udc00\"", "\U00010000"},
		{"\"\\uDBFF\\uDFFF\"", "\U0010ffff"},
		{"\"\\ufffd\"", "�"},
		{"\"\\\\u0000\"", "\\u0000"},
		{"\"\\\\ud800\"", "\\ud800"},
		{"\"a\\\"b\"", "a\"b"},
	} {
		raw := []byte(tc.raw)
		value, err := String(raw)
		if err != nil || value != tc.want || !Valid(raw) || !Valid([]byte("{"+tc.raw+":1}")) {
			t.Fatalf("raw=%s value=%q err=%v", tc.raw, value, err)
		}
	}
	for _, raw := range []string{
		"\"\\ud800\"", "\"\\udc00\\ud800\"", "\"\\ud800\\uD800\"",
		"\"\\u0000\"", "\"\\u123\"", "\"\\ud800\\\\udc00\"", "\"\\uZZZZ\"",
	} {
		if value, err := String([]byte(raw)); err != ErrInvalid || value != "" || Valid([]byte(raw)) || Valid([]byte("{"+raw+":1}")) {
			t.Errorf("invalid Unicode string %s value=%q error=%v", raw, value, err)
		}
	}
	for _, raw := range []string{"\x00", "null\x00", "\"\\\x00\""} {
		if ValidateUnicode([]byte(raw)) != ErrInvalid {
			t.Errorf("accepted raw NUL in %q", raw)
		}
	}
}

func TestExactlyOneDocumentAllowsOnlyJSONWhitespace(t *testing.T) {
	const document = "{\"x\":9007199254740993}"
	raw := []byte(" \r\n" + document + " \n\r\t")
	if got, err := Canonical(raw); err != nil || string(got) != document {
		t.Fatalf("canonical=%s error=%v", got, err)
	}
	for _, suffix := range []string{" true", "\n{}", "[]", "\t1", "\v", "\u00a0", "\u2028", ","} {
		raw := []byte(document + suffix)
		if got, err := Canonical(raw); err != ErrInvalid || got != nil || Valid(raw) {
			t.Errorf("accepted trailing bytes %q as %q (error %v)", suffix, got, err)
		}
	}
}
