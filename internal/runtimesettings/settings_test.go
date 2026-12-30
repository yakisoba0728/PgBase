package runtimesettings

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/yakisoba0728/PgBase/internal/validation"
)

func TestValidationNamesTheRejectedSection(t *testing.T) {
	settings := Default()
	settings.Backups.Keep = -1
	var invalid *validation.Error
	if err := validate(settings); !errors.Is(err, ErrInvalid) || !errors.As(err, &invalid) || invalid.Details[0].Field != "backups" {
		t.Fatalf("backups error = %v", err)
	}
	settings = Default()
	settings.Proxy.TrustedProxyCIDRs = []string{"10.0.0.1/8"}
	if err := validate(settings); !errors.As(err, &invalid) || invalid.Details[0].Field != "proxy.trustedProxyCIDRs" {
		t.Fatalf("proxy error = %v", err)
	}
}

func TestDefaultRatePoliciesAreValidatedAndBounded(t *testing.T) {
	settings := Default()
	if err := validate(settings); err != nil {
		t.Fatal(err)
	}
	settings.RateLimits.User.WindowSeconds = 0
	if err := validate(settings); !errors.Is(err, ErrInvalid) {
		t.Fatalf("zero window error = %v", err)
	}
	settings = Default()
	settings.RateLimits.Admin.NetworkMaxFailures = 10001
	if err := validate(settings); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unbounded threshold error = %v", err)
	}
}

func TestUpdatePublicationOwnsRateLimitSlicesAcrossInputsSnapshotsAndListeners(t *testing.T) {
	input := Default()
	input.RateLimits.Rules = []APIRateRule{{Label: "/api/", Duration: 60, MaxRequests: 10}}
	input.RateLimits.ExcludedIPs = []string{"127.0.0.1"}
	controller := &Controller{}
	var first, second Settings
	controller.Subscribe(func(snapshot Settings) {
		first = snapshot
		first.RateLimits.Rules[0].Label = "first-listener"
		first.RateLimits.ExcludedIPs[0] = "192.0.2.1"
	})
	controller.Subscribe(func(snapshot Settings) { second = snapshot })

	returned := controller.publish(input, nil)
	input.RateLimits.Rules[0].Label = "caller-input"
	input.RateLimits.ExcludedIPs[0] = "198.51.100.1"
	returned.RateLimits.Rules[0].Label = "returned"
	returned.RateLimits.ExcludedIPs[0] = "203.0.113.1"

	got := controller.Get()
	if got.RateLimits.Rules[0].Label != "/api/" || got.RateLimits.ExcludedIPs[0] != "127.0.0.1" {
		t.Fatalf("published settings were mutated: %#v", got.RateLimits)
	}
	if second.RateLimits.Rules[0].Label != "/api/" || second.RateLimits.ExcludedIPs[0] != "127.0.0.1" {
		t.Fatalf("listener snapshots share storage: %#v", second.RateLimits)
	}

	got.RateLimits.Rules[0].Label = "get-result"
	got.RateLimits.ExcludedIPs[0] = "203.0.113.2"
	if again := controller.Get(); again.RateLimits.Rules[0].Label != "/api/" || again.RateLimits.ExcludedIPs[0] != "127.0.0.1" {
		t.Fatalf("Get result mutated the published settings: %#v", again.RateLimits)
	}
}

func TestGetRateLimitSnapshotsAreSafeForConcurrentCallerMutation(t *testing.T) {
	controller := &Controller{value: Default()}
	controller.value.RateLimits.Rules = []APIRateRule{{Label: "/api/", Duration: 60, MaxRequests: 10}}
	controller.value.RateLimits.ExcludedIPs = []string{"127.0.0.1"}

	var workers sync.WaitGroup
	for i := 0; i < 32; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for j := 0; j < 100; j++ {
				snapshot := controller.Get()
				snapshot.RateLimits.Rules[0].Label = "local"
				snapshot.RateLimits.ExcludedIPs[0] = "192.0.2.1"
			}
		}()
	}
	workers.Wait()
	if got := controller.Get(); got.RateLimits.Rules[0].Label != "/api/" || got.RateLimits.ExcludedIPs[0] != "127.0.0.1" {
		t.Fatalf("concurrent snapshot mutations changed live settings: %#v", got.RateLimits)
	}
}

func TestEmptyListsAreReturnedAsArrays(t *testing.T) {
	raw, err := json.Marshal(clone(Default()))
	if err != nil {
		t.Fatal(err)
	}
	if text := string(raw); !strings.Contains(text, `"trustedProxyCIDRs":[]`) || !strings.Contains(text, `"rules":[]`) || !strings.Contains(text, `"excludedIPs":[]`) {
		t.Fatalf("settings document = %s", text)
	}
}

func TestSettingsDocumentUsesDatabaseRevisionAndDefaults(t *testing.T) {
	key := deriveKey([]byte(strings.Repeat("x", 32)))
	for _, tc := range []struct {
		raw     string
		invalid bool
	}{
		{`{"batch":{"enabled":false},"logs":{"includeIP":true},"revision":999}`, false},
		{`{"batch":{"maxRequests":0}}`, true},
	} {
		ciphertext, err := encryptDocument(key, []byte(tc.raw))
		if err != nil {
			t.Fatal(err)
		}
		document := settingsDocument{ciphertext: ciphertext, revision: 7}
		got, err := document.decode(key)
		if tc.invalid {
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("explicit invalid value accepted: %v", err)
			}
			continue
		}
		want := Default()
		want.Batch.Enabled, want.Logs.IncludeIP, want.Revision = false, true, 7
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("legacy document = %+v, err = %v", got, err)
		}
		encoded, err := encodeSettings(key, got)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := decryptDocument(key, encoded)
		if err != nil {
			t.Fatal(err)
		}
		var saved Settings
		if err := json.Unmarshal(raw, &saved); err != nil {
			t.Fatal(err)
		}
		want.Revision = 0
		if !reflect.DeepEqual(saved, want) || got.Revision != 7 {
			t.Fatalf("stored revision = %d, caller revision = %d", saved.Revision, got.Revision)
		}
	}
}

func TestPublicationKeepsListenersAndCiphertextOnTheSameRevision(t *testing.T) {
	controller := &Controller{}
	input := Default()
	input.Revision = 4
	input.Proxy.TrustedProxyCIDRs = []string{"10.0.0.0/8"}
	data := []byte("committed")
	controller.Subscribe(func(Settings) {
		// The listener has access to the caller's original slice too.
		input.Proxy.TrustedProxyCIDRs[0] = "192.0.2.0/24"
	})
	notifications := 0
	controller.Subscribe(func(snapshot Settings) {
		notifications++
		if !reflect.DeepEqual(snapshot, controller.Get()) || string(controller.ciphertext) != "committed" {
			t.Fatalf("listener saw a different document: %+v", snapshot)
		}
	})
	published := controller.publish(input, data)
	data[0] = 'X'
	if published.Proxy.TrustedProxyCIDRs[0] != "10.0.0.0/8" {
		t.Fatal("listener mutation changed the published result")
	}
	stale := Default()
	stale.Revision = 3
	controller.publish(stale, []byte("stale"))
	proxies := controller.TrustedProxies()
	if notifications != 1 || !reflect.DeepEqual(controller.Get(), published) ||
		len(proxies) != 1 || proxies[0].String() != "10.0.0.0/8" || string(controller.ciphertext) != "committed" {
		t.Fatalf("stale publication changed revision %d or its related state", published.Revision)
	}
}

func TestRateLimitBoundsAndAudienceUniqueness(t *testing.T) {
	v := Default()
	v.RateLimits.Admin = AuthRatePolicy{AccountMaxFailures: 1, NetworkMaxFailures: 10000, WindowSeconds: 86400, BlockSeconds: 604800}
	v.RateLimits.User = UserRatePolicy{AccountMaxFailures: 10000, NetworkMaxFailures: 1, RegistrationNetworkMaxFailures: 10000, WindowSeconds: 1, BlockSeconds: 1}
	v.RateLimits.Rules = []APIRateRule{
		{Label: "GET /orders", Audience: "@auth", Duration: 86400, MaxRequests: 100000},
		{Label: "GET /orders", Audience: "@guest", Duration: 1, MaxRequests: 1},
	}
	v.RateLimits.ExcludedIPs = []string{"::1", "192.0.2.0/24"}
	if err := validate(v); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		field  string
		change func(*RateLimits)
	}{
		{"rateLimits", func(r *RateLimits) { r.Admin.BlockSeconds++ }},
		{"rateLimits", func(r *RateLimits) { r.User.BlockSeconds-- }},
		{"rateLimits", func(r *RateLimits) { r.User.RegistrationNetworkMaxFailures++ }},
		{"rateLimits.rules", func(r *RateLimits) { r.Rules[1].Audience = r.Rules[0].Audience }},
		{"rateLimits.excludedIPs", func(r *RateLimits) { r.ExcludedIPs[1] = "invalid" }},
	} {
		candidate := clone(v)
		tc.change(&candidate.RateLimits)
		err := validate(candidate)
		var invalid *validation.Error
		if !errors.Is(err, ErrInvalid) || !errors.As(err, &invalid) || len(invalid.Details) != 1 || invalid.Details[0].Field != tc.field {
			t.Fatalf("expected %s, got %v", tc.field, err)
		}
	}
}
