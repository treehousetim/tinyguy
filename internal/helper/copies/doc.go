// Package copies is the account helper's operations from provision.py: _my_copy, copy_check/files/diff/remove/keep, the git ops, cleanup_get/settings/run, _teardown ... forget_repo (lines 5623-6138).
//
// Owner: the "copies-cleanup" unit (PORT.md). Each operation registers itself in an init function
// with helper.Register (the name, the Python's READ_ONLY_OPS / UNLOCKED_OPS mode, the
// function).
package copies
