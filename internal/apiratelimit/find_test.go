package apiratelimit

import (
	"slices"
	"testing"

	"github.com/yakisoba0728/PgBase/internal/runtimesettings"
)

// The most specific rule wins whatever order the operator saved the rules in,
// so a catch-all or a short prefix cannot shadow a stricter rule for a route.
func TestFindPicksTheMostSpecificRuleIndependentOfOrder(t *testing.T) {
	rule := func(label, audience string, maximum int) runtimesettings.APIRateRule {
		return runtimesettings.APIRateRule{Label: label, Audience: audience, Duration: 60, MaxRequests: maximum}
	}
	for _, test := range []struct {
		name     string
		rules    []runtimesettings.APIRateRule
		method   string
		path     string
		audience string
		want     string
	}{
		{name: "exact beats the catch-all", rules: []runtimesettings.APIRateRule{rule("/", "", 300), rule("/api/v1/auth/login", "", 5)},
			method: "POST", path: "/api/v1/auth/login", audience: "@guest", want: "/api/v1/auth/login"},
		{name: "longer prefix wins", rules: []runtimesettings.APIRateRule{rule("/api/", "", 300), rule("/api/v1/", "", 50)},
			method: "GET", path: "/api/v1/x", audience: "@guest", want: "/api/v1/"},
		{name: "audience-specific beats audience-less for a guest", rules: []runtimesettings.APIRateRule{rule("/x", "", 300), rule("/x", "@guest", 5)},
			method: "GET", path: "/x", audience: "@guest", want: "/x@guest"},
		{name: "audience-less applies to the other audience", rules: []runtimesettings.APIRateRule{rule("/x", "", 300), rule("/x", "@guest", 5)},
			method: "GET", path: "/x", audience: "@auth", want: "/x"},
		{name: "method-qualified exact beats plain exact", rules: []runtimesettings.APIRateRule{rule("/x", "", 300), rule("GET /x", "", 5)},
			method: "GET", path: "/x", audience: "@guest", want: "GET /x"},
		{name: "plain exact beats a method-qualified prefix", rules: []runtimesettings.APIRateRule{rule("GET /api/", "", 300), rule("/api/x", "", 5)},
			method: "GET", path: "/api/x", audience: "@guest", want: "/api/x"},
		{name: "method-qualified prefix wins a length tie", rules: []runtimesettings.APIRateRule{rule("/api/", "", 300), rule("GET /api/", "", 5)},
			method: "GET", path: "/api/x", audience: "@guest", want: "GET /api/"},
		{name: "catch-all still applies alone", rules: []runtimesettings.APIRateRule{rule("/", "", 300), rule("/other", "", 5)},
			method: "GET", path: "/api/x", audience: "@guest", want: "/"},
	} {
		for _, reversed := range []bool{false, true} {
			rules := slices.Clone(test.rules)
			if reversed {
				slices.Reverse(rules)
			}
			got, ok := find(rules, []string{test.method + " " + test.path, test.path, "/"}, test.audience)
			label := got.Label + got.Audience
			if !ok || label != test.want {
				t.Fatalf("%s (reversed=%t): rule=%q found=%t, want %q", test.name, reversed, label, ok, test.want)
			}
		}
	}
	if _, ok := find([]runtimesettings.APIRateRule{rule("/other", "", 5)}, []string{"GET /api/x", "/api/x", "/"}, "@guest"); ok {
		t.Fatal("an unrelated exact rule matched")
	}
}
