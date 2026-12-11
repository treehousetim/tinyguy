// Package mail ports lib/tinyguy/mail.py: email from a machine, alerts to its admins, and
// invitations. Through Resend.
//
//	dev mail setup [--alerts-to a@x,b@y] [--new-key]   once per machine (root)
//	dev mail status                                     what's set up
//	dev mail test [address]                             send one test message
//
// How it fits together:
//   - The machine's config names the sending domain: `mail_domain = "example.com"`.
//   - `setup` takes a Resend full-access key once (typed, hidden, never stored): it adds
//     the domain to Resend (or finds it), puts Resend's DKIM/SPF records in DNS through
//     the [dns] provider's API (same credentials as `dev dns`; with a provider tinyguy has
//     no records client for, it prints them to create by hand), asks Resend to verify, and
//     makes a sending-only key limited to that domain. That one is kept, in
//     /etc/tinyguy/mail.env (root, 600), with MAIL_FROM and ALERTS_TO.
//   - `apply` (run by setup/base.sh, so every machine and every `dev upgrade` gets it)
//     writes the system side: msmtp as /usr/sbin/sendmail, relaying to smtp.resend.com
//     with that key; /etc/aliases sending root's mail to ALERTS_TO (smartd's disk
//     warnings, unattended-upgrades errors); and an OnFailure= hook on the services that
//     matter, so a crash or a Wi-Fi interface going down emails the admins
//     (tinyguy-alert@.service, at most one message per unit per hour).
//   - `daily` (tinyguy-mail-daily.timer): certificate expiry and disk space.
//   - Invitations: the Users page can email one, through the root helper.
//
// Only root can send: /etc/msmtprc and mail.env are root-only, so the people working on
// the machine can't use it to send mail.
//
// Command: `tinyguy mail setup|status|test|apply|alert|daily`. Owner: the "dns-mail" unit
// (PORT.md).
package mail
