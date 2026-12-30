// Package jsonvalue provides strict JSON validation shared by HTTP, schema,
// and record boundaries before values reach PostgreSQL or encoding/json.
package jsonvalue

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	postgresNumericMaxIntegerDigits  = 131072
	postgresNumericMaxFractionDigits = 16383
	maximumUsefulExponent            = postgresNumericMaxIntegerDigits + postgresNumericMaxFractionDigits
)

var ErrInvalid = errors.New("invalid JSON value")

var jsonNumberLexeme = regexp.MustCompile(`^-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?$`)

// ValidateUnicode rejects byte-invalid UTF-8, NUL, and unpaired UTF-16
// surrogate escapes before encoding/json can replace them with U+FFFD.
func ValidateUnicode(raw []byte) error {
	if !utf8.Valid(raw) {
		return ErrInvalid
	}
	inString := false
	for index := 0; index < len(raw); index++ {
		switch c := raw[index]; {
		case c == 0:
			return ErrInvalid
		case c == '"':
			inString = !inString
		case !inString:
			continue
		case c < 0x20:
			return ErrInvalid
		case c == '\\':
			width := escapeWidth(raw[index:])
			if width == 0 {
				return ErrInvalid
			}
			index += width - 1
		}
	}
	if inString {
		return ErrInvalid
	}
	return nil
}

// Consume an entire escape, including the second half of a surrogate pair.
// A doubled backslash quotes itself, so its following text is never decoded
// as another escape. Leave non-Unicode escape syntax to encoding/json.
func escapeWidth(raw []byte) int {
	if len(raw) < 2 || raw[1] == 0 {
		return 0
	}
	if raw[1] != 'u' {
		return 2
	}
	first, ok := unicodeEscape(raw)
	if !ok || first == 0 {
		return 0
	}
	if !utf16.IsSurrogate(first) {
		return 6
	}
	second, ok := unicodeEscape(raw[6:])
	if !ok || utf16.DecodeRune(first, second) == utf8.RuneError {
		return 0
	}
	return 12
}

// Valid reports whether raw is one strict JSON value whose strings and
// numbers can be represented by PostgreSQL jsonb.
func Valid(raw []byte) bool {
	_, err := decode(raw)
	return err == nil
}

// Canonical returns encoding/json's deterministic representation after strict
// PostgreSQL-compatible validation.
func Canonical(raw []byte) ([]byte, error) {
	value, err := decode(raw)
	if err != nil {
		return nil, err
	}
	canonical, err := json.Marshal(value)
	if err != nil {
		return nil, ErrInvalid
	}
	return canonical, nil
}

func String(raw []byte) (string, error) {
	if len(raw) < 2 || raw[0] != '"' || ValidateUnicode(raw) != nil {
		return "", ErrInvalid
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", ErrInvalid
	}
	return value, nil
}

// ValidPostgresNumber reports whether a JSON number lexeme is within
// PostgreSQL numeric/jsonb's documented digit limits.
func ValidPostgresNumber(raw string) bool {
	return jsonNumberLexeme.MatchString(raw) && postgresNumberInRange(raw)
}

// The caller has already established the JSON number grammar. Inspect the
// decimal point and exponent directly without converting to a floating point
// value or concatenating the potentially very large digit strings.
func postgresNumberInRange(raw string) bool {
	unsigned := strings.TrimPrefix(raw, "-")
	exponent := 0
	if position := strings.IndexAny(unsigned, "eE"); position >= 0 {
		parsed, err := strconv.Atoi(unsigned[position+1:])
		if err != nil || parsed > maximumUsefulExponent || parsed < -maximumUsefulExponent {
			return false
		}
		exponent = parsed
		unsigned = unsigned[:position]
	}
	whole, fraction, _ := strings.Cut(unsigned, ".")
	// PostgreSQL preserves lexical scale even for trailing zeros and an
	// all-zero value. A negative exponent consumes that budget too.
	if len(fraction) > postgresNumericMaxFractionDigits+exponent {
		return false
	}
	// JSON forbids leading zeros in a nonzero integer part.
	if whole != "0" {
		return len(whole) <= postgresNumericMaxIntegerDigits-exponent
	}
	// For 0.00... the leading fractional zeros do not become significant
	// integer digits when a positive exponent moves the decimal point.
	first := strings.IndexAny(fraction, "123456789")
	return first < 0 || exponent-first <= postgresNumericMaxIntegerDigits
}

func decode(raw []byte) (any, error) {
	if err := ValidateUnicode(raw); err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, ErrInvalid
	}
	// Only the four JSON whitespace bytes may follow the first value.
	// Avoid decoding an entire second document just to reject it.
	if len(bytes.TrimLeft(raw[decoder.InputOffset():], " \t\r\n")) != 0 {
		return nil, ErrInvalid
	}
	if !validDecodedNumbers(value) {
		return nil, ErrInvalid
	}
	return value, nil
}

func validDecodedNumbers(value any) bool {
	switch value := value.(type) {
	case nil, bool, string:
		// ValidateUnicode already checked every string and object key.
		return true
	case json.Number:
		return postgresNumberInRange(value.String())
	case []any:
		for _, item := range value {
			if !validDecodedNumbers(item) {
				return false
			}
		}
		return true
	case map[string]any:
		for _, item := range value {
			if !validDecodedNumbers(item) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func unicodeEscape(raw []byte) (rune, bool) {
	if len(raw) < 6 || raw[0] != '\\' || raw[1] != 'u' {
		return 0, false
	}
	var value rune
	for _, character := range raw[2:6] {
		value <<= 4
		switch {
		case character >= '0' && character <= '9':
			value += rune(character - '0')
		case character >= 'a' && character <= 'f':
			value += rune(character-'a') + 10
		case character >= 'A' && character <= 'F':
			value += rune(character-'A') + 10
		default:
			return 0, false
		}
	}
	return value, true
}
