package api

import (
	"net"
	"net/url"
	"strings"
)

// CanonicalOrigin returns origin in the form a browser serializes it in an
// Origin header: a lowercase scheme and host and no default port (443 for
// https, 80 for http). Configured origins are compared against that header, so
// a configured "https://Host.example:443" must mean "https://host.example"
// rather than an origin no browser ever sends.
func CanonicalOrigin(origin *url.URL) *url.URL {
	if origin == nil {
		return nil
	}
	canonical := *origin
	canonical.Scheme = strings.ToLower(origin.Scheme)
	canonical.Host = canonicalAuthority(canonical.Scheme, origin.Host)
	return &canonical
}

// canonicalAuthority lowercases host and removes the scheme's default port.
func canonicalAuthority(scheme, host string) string {
	scheme = strings.ToLower(scheme)
	hostname, port := host, ""
	if split, splitPort, err := net.SplitHostPort(host); err == nil {
		hostname, port = split, splitPort
	}
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	hostname = strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(hostname, "["), "]"))
	if port != "" {
		return net.JoinHostPort(hostname, port)
	}
	if strings.Contains(hostname, ":") {
		return "[" + hostname + "]"
	}
	return hostname
}

// canonicalOriginString canonicalizes a serialized origin. A value that is not
// an http(s) origin, such as the opaque "null", is returned unchanged.
func canonicalOriginString(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" ||
		parsed.User != nil || parsed.Opaque != "" || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return raw
	}
	return CanonicalOrigin(parsed).String()
}
