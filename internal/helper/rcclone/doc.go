// Package rcclone is the account helper's operations from provision.py: gh_access, rc_note, claude_ready, _linger, rc_set, op_rc, op_rc_status, clone_unit, clone_progress, clone_state, op_clone, start_clone (lines 3730-4031).
//
// Owner: the "helper-projects" unit (PORT.md). Each operation registers itself in an init function
// with helper.Register (the name, the Python's READ_ONLY_OPS / UNLOCKED_OPS mode, the
// function).
package rcclone
