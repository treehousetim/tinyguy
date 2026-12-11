// Package accounts is the account helper's operations from provision.py: op_status, op_welcome, ensure_docker, op_docker, op_git (lines 837-998, 2062-2081), op_list, mail_ready, op_invite, op_set_role, op_revoke, stop_person (5307-5426). It also sets users.Hooks (dev users docker / revoke).
//
// Owner: the "helper-accounts" unit (PORT.md). Each operation registers itself in an init function
// with helper.Register (the name, the Python's READ_ONLY_OPS / UNLOCKED_OPS mode, the
// function).
package accounts
