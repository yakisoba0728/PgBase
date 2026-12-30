// Package fieldvalue validates reusable scalar field constraints without
// depending on schema or query packages.
package fieldvalue

import (
	"fmt"
	"math/big"
	"net/mail"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	maxPatternBytes       = 1024
	maxGeneratedTextBytes = 2048
	maxDecimalBytes       = 1000
)

type Options struct {
	MinLength, MaxLength                 *int
	MinSelect, MaxSelect                 *int
	Pattern, Format, AutogeneratePattern string
	AllowedDomains, DeniedDomains        []string
	AllowedValues                        []string
	Min, Max                             *string
}

func ValidateDefinition(kind string, o Options) error {
	hasDomains := len(o.AllowedDomains) > 0 || len(o.DeniedDomains) > 0
	hasTextOptions := o.MinLength != nil || o.MaxLength != nil || o.Pattern != "" ||
		o.Format != "" || hasDomains || o.AutogeneratePattern != ""
	hasSelectionBounds := o.MinSelect != nil || o.MaxSelect != nil
	numericKind := kind == "integer" || kind == "bigint" || kind == "numeric"

	// Preserve the first diagnostic for definitions with multiple errors.
	switch {
	case hasTextOptions && kind != "text":
		return fmt.Errorf("text options require text type")
	case len(o.AllowedValues) > 0 && kind != "text" && kind != "jsonb":
		return fmt.Errorf("allowed values require text or jsonb")
	case hasSelectionBounds && kind != "jsonb":
		return fmt.Errorf("selection bounds require jsonb")
	case hasSelectionBounds && len(o.AllowedValues) == 0:
		return fmt.Errorf("selection bounds require allowed values")
	case !validSizeBounds(o.MinSelect, o.MaxSelect):
		return fmt.Errorf("invalid selection bounds")
	case (o.Min != nil || o.Max != nil) && !numericKind:
		return fmt.Errorf("bounds require numeric type")
	case !validSizeBounds(o.MinLength, o.MaxLength):
		return fmt.Errorf("invalid length bounds")
	}
	if o.Pattern != "" {
		if len(o.Pattern) > maxPatternBytes {
			return fmt.Errorf("pattern too long")
		}
		if _, err := regexp.Compile(o.Pattern); err != nil {
			return fmt.Errorf("invalid pattern")
		}
	}
	if o.Format != "" && o.Format != "email" && o.Format != "url" {
		return fmt.Errorf("invalid format")
	}
	if hasDomains && o.Format == "" {
		return fmt.Errorf("domains require format")
	}
	if _, err := NormalizeDomains(o.AllowedDomains); err != nil {
		return err
	}
	if _, err := NormalizeDomains(o.DeniedDomains); err != nil {
		return err
	}
	if len(o.AllowedValues) > 1000 {
		return fmt.Errorf("too many allowed values")
	}
	if len(o.AllowedValues) > 1 && len(selectionSet(o.AllowedValues)) != len(o.AllowedValues) {
		return fmt.Errorf("duplicate values")
	}
	if o.AutogeneratePattern != "" {
		if err := ValidateRandomPattern(o.AutogeneratePattern, maxGeneratedTextBytes); err != nil {
			return fmt.Errorf("invalid autogenerate pattern: %w", err)
		}
	}
	low, err := parseOptionalDecimal(o.Min)
	if err != nil {
		return err
	}
	high, err := parseOptionalDecimal(o.Max)
	if err != nil {
		return err
	}
	if low != nil && high != nil && low.Cmp(high) > 0 {
		return fmt.Errorf("invalid numeric bounds")
	}
	return nil
}

func validSizeBounds(low, high *int) bool {
	return (low == nil || *low >= 0) && (high == nil || *high >= 0) &&
		(low == nil || high == nil || *low <= *high)
}

func sizeViolation(size int, low, high *int, below, above string) string {
	if low != nil && size < *low {
		return below
	}
	if high != nil && size > *high {
		return above
	}
	return ""
}

func ValidateText(value string, o Options) string {
	if o.MinLength != nil || o.MaxLength != nil {
		if code := sizeViolation(utf8.RuneCountInString(value), o.MinLength, o.MaxLength, "min_length", "max_length"); code != "" {
			return code
		}
	}
	if o.Pattern != "" {
		pattern, err := regexp.Compile(o.Pattern)
		if err != nil || !pattern.MatchString(value) {
			return "pattern"
		}
	}
	if len(o.AllowedValues) > 0 && !slices.Contains(o.AllowedValues, value) {
		return "allowed_value"
	}
	var host string
	switch o.Format {
	case "email":
		address, err := mail.ParseAddress(value)
		_, domain, found := strings.Cut(value, "@")
		if err != nil || address.Address != value || !found || strings.Contains(domain, "@") {
			return "email"
		}
		host = domain
	case "url":
		u, err := url.ParseRequestURI(value)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			return "url"
		}
		host = u.Hostname()
		if host == "" {
			return "url"
		}
	}
	if len(o.AllowedDomains) > 0 || len(o.DeniedDomains) > 0 {
		host = strings.ToLower(strings.TrimSuffix(host, "."))
		if domainMatches(host, o.DeniedDomains) || len(o.AllowedDomains) > 0 && !domainMatches(host, o.AllowedDomains) {
			return "domain"
		}
	}
	return ""
}

func ValidateSelection(values []string, o Options) string {
	if code := sizeViolation(len(values), o.MinSelect, o.MaxSelect, "min_select", "max_select"); code != "" {
		return code
	}
	switch len(values) {
	case 0:
		return ""
	case 1:
		if !slices.Contains(o.AllowedValues, values[0]) {
			return "allowed_value"
		}
		return ""
	}

	// Use one lookup per choice. Check in input order so a disallowed value
	// and a duplicate still report whichever violation occurred first.
	selected := selectionSet(o.AllowedValues)
	for _, value := range values {
		seen, allowed := selected[value]
		if !allowed {
			return "allowed_value"
		}
		if seen {
			return "duplicate_value"
		}
		selected[value] = true
	}
	return ""
}

func selectionSet(allowed []string) map[string]bool {
	selected := make(map[string]bool, len(allowed))
	for _, value := range allowed {
		selected[value] = false
	}
	return selected
}

func ValidateNumeric(value string, o Options) string {
	// The lexical check is sufficient for unconstrained fields. Only build
	// exact rationals when a comparison is needed.
	if o.Min == nil && o.Max == nil {
		if !validDecimal(value) {
			return "invalid"
		}
		return ""
	}
	number, err := parseOptionalDecimal(&value)
	if err != nil {
		return "invalid"
	}
	low, err := parseOptionalDecimal(o.Min)
	if err != nil {
		return "invalid"
	}
	if low != nil && number.Cmp(low) < 0 {
		return "min"
	}
	high, err := parseOptionalDecimal(o.Max)
	if err != nil {
		return "invalid"
	}
	if high != nil && number.Cmp(high) > 0 {
		return "max"
	}
	return ""
}

var decimal = regexp.MustCompile(`^-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?$`)

func validDecimal(value string) bool {
	return len(value) <= maxDecimalBytes && decimal.MatchString(value)
}

func parseOptionalDecimal(value *string) (*big.Rat, error) {
	if value == nil {
		return nil, nil
	}
	if validDecimal(*value) {
		if number, ok := new(big.Rat).SetString(*value); ok {
			return number, nil
		}
	}
	return nil, fmt.Errorf("invalid numeric bound")
}

func domainMatches(host string, domains []string) bool {
	for _, d := range domains {
		d = strings.ToLower(strings.Trim(strings.TrimSpace(d), "."))
		if host == d || strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return false
}

// NormalizeDomains returns the stable schema representation used by catalog,
// snapshot and export paths. Domain values are ASCII DNS names; callers may
// use their punycode form for internationalized names.
func NormalizeDomains(values []string) ([]string, error) {
	if values == nil {
		return nil, nil
	}
	if len(values) > 256 {
		return nil, fmt.Errorf("too many domains")
	}
	result := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		value = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(value), "."))
		if !validDomain(value) {
			return nil, fmt.Errorf("invalid domain")
		}
		if _, exists := seen[value]; exists {
			return nil, fmt.Errorf("duplicate domain")
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	slices.Sort(result)
	return result, nil
}

func validDomain(value string) bool {
	if len(value) == 0 || len(value) > 253 {
		return false
	}
	for _, label := range strings.Split(value, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for index := range len(label) {
			current := label[index]
			if current != '-' && !(current >= 'a' && current <= 'z') && !(current >= '0' && current <= '9') {
				return false
			}
		}
	}
	return true
}

// SplitFilterModifier separates the one adopted query modifier from a logical
// field path. Unknown or repeated modifiers are rejected by the parser.
func SplitFilterModifier(value string) (string, string, bool) {
	name, modifier, found := strings.Cut(value, ":")
	if !found {
		return value, "", true
	}
	switch modifier {
	case "lower", "length", "each", "isset", "changed":
		return name, modifier, name != ""
	default:
		return "", "", false
	}
}
