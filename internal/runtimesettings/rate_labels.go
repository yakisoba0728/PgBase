package runtimesettings

import (
	"strings"
	"unicode"
)

func validRateLabelLength(label string) bool {
	return len(label) > 0 && len(label) <= 256
}

func validAPIRateLabel(label string) bool {
	if !validRateLabelLength(label) {
		return false
	}
	if !strings.HasPrefix(label, "/") {
		method, route, ok := strings.Cut(label, " ")
		if !ok || method == "" {
			return false
		}
		for _, letter := range method {
			if letter < 'A' || letter > 'Z' {
				return false
			}
		}
		label = route
	}
	return strings.HasPrefix(label, "/") && !strings.ContainsAny(label, "?#") &&
		strings.IndexFunc(label, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) < 0
}
