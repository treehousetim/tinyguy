// Package dns ports lib/tinyguy/dns.py: public DNS for this machine's names,
// `dev dns [--apply]`.
//
// The dev sites (*.<domain>) and the dashboard (dashboard_host) point at this machine's
// tailnet addresses, so only tailnet devices can connect, while every device can look the
// names up (phones whose Tailscale DNS lags still work).
//
// The provider is the config's [dns] table (internal/dnsprovider). With a provider that
// has a records client (DigitalOcean, Cloudflare, Hetzner, Porkbun, Gandi) it works
// through the provider's API: it runs as root (via `dev dns`) and reads the credentials
// Caddy uses for certificates (/etc/edge/dns.env, or /etc/edge/do.env). Without --apply it
// only reports. It creates missing A/AAAA records and corrects ones with the wrong
// address; it never deletes a record, and leaves names it doesn't own alone. With any
// other provider it prints the records to create by hand.
//
// `tinyguy dns check [--env-file PATH]`: try the configured provider's credentials (the
// credentials file, or PATH) against the domain's zone, and print the answer. Exit 0: they
// work; 1: they don't; 3: this provider's can't be checked here.
//
// Owner: the "dns-mail" unit (PORT.md).
package dns
