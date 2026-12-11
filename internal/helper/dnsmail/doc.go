// Package dnsmail is the account helper's operations from provision.py: op_mail_status, op_mail_test, _dns_saved, _dns_request, _cert_status, op_dns_get, op_dns_check, op_dns_set, op_dns_apply, op_dns_records (lines 2343-2582; _write_root_file is helper.WriteRootFile).
//
// Owner: the "dns-mail" unit (PORT.md). Each operation registers itself in an init function
// with helper.Register (the name, the Python's READ_ONLY_OPS / UNLOCKED_OPS mode, the
// function).
package dnsmail
