// Package dnsjob ports lib/tinyguy/dnsjob.py: applying a DNS provider change, install.sh
// as the machine account, in the background.
//
// The Settings page's DNS section saves the provider ([dns] in /etc/tinyguy/config.toml)
// and its credentials (/etc/edge/dns.env), then starts this job through the account helper
// (op dns_apply), as its own transient systemd unit (tinyguy-dns-apply), because
// install.sh restarts the helper and the dashboard while it runs. install.sh rebuilds the
// edge web server's image with the provider's Caddy module, restarts it, and checks the
// certificates. While the image is rebuilt, HTTPS stops for every site, the dashboard's
// included.
//
// The job's state is /var/lib/tinyguy/dns-apply.json (root's, mode 644: the dashboard
// reads it): running, started, finished, error, and the last lines of install.sh's output.
// Every credential value in the credentials file is replaced by "[hidden]" in that output,
// and terminal color codes are removed, before it is written.
//
//	tinyguy dnsjob run | status
//
// Owner: the "dns-mail" unit (PORT.md).
package dnsjob
