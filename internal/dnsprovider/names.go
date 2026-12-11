// Package dnsprovider ports lib/tinyguy/dnsprovider.py: who serves the domain's DNS, the
// Caddy DNS module for each provider, and the records clients.
//
// This file (names.go) is the foundation's: the provider names and the [dns] checks that
// internal/config needs to read a machine's config. The DNS unit owns every other file in
// this package and keeps Names in step with its Providers table (a test there checks it).
package dnsprovider

import (
	"regexp"
	"strings"
)

// DefaultProvider is the provider of a machine whose config has no [dns] table.
const DefaultProvider = "digitalocean"

// Manual is the provider name for any other Caddy DNS module: its records are created by hand.
const Manual = "manual"

// Names are the providers a config may name, in the order the Python's PROVIDERS lists
// them, then Manual.
var Names = []string{"digitalocean", "cloudflare", "route53", "hetzner", "porkbun", "namecheap", "gandi", Manual}

// ModuleRE is a Go module path, optionally @version: what xcaddy's --with takes.
var ModuleRE = regexp.MustCompile(`^[a-z0-9.-]+\.[a-z]{2,}(/[A-Za-z0-9._~-]+)+(@[A-Za-z0-9._+-]+)?$`)

var caddyDNSStart = regexp.MustCompile(`^[a-z0-9_]+(\s|$)`)

// KnownName reports whether name is one of Names.
func KnownName(name string) bool {
	for _, n := range Names {
		if n == name {
			return true
		}
	}
	return false
}

// CheckCaddyDNS says why text can't follow `dns` in a tls block, or "" when it can.
func CheckCaddyDNS(text string) string {
	// Python's re.match with \s|$: $ also matches before a final newline.
	if !caddyDNSStart.MatchString(text) && !caddyDNSStart.MatchString(strings.TrimSuffix(text, "\n")) {
		return `caddy_dns must start with the module's provider name, e.g. "porkbun {env.PORKBUN_API_KEY} …"`
	}
	depth := 0
	for _, ch := range text {
		switch ch {
		case '{':
			depth++
		case '}':
			depth--
		}
		if depth < 0 {
			break
		}
	}
	if depth != 0 {
		return "caddy_dns has unbalanced braces"
	}
	if strings.ContainsAny(text, "#`") {
		return "caddy_dns may not contain '#' or '`'"
	}
	return ""
}
