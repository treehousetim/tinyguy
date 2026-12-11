// Package system is the account helper's operations from provision.py: op_upgrade_check, op_upgrade_start, op_upgrade_settings, op_reboot_get, _working, op_reboot_settings, op_reboot_now, op_reboot_cancel, op_system_get (lines 2192-2342).
//
// Owner: the "upgrade-reboot" unit (PORT.md). Each operation registers itself in an init function
// with helper.Register (the name, the Python's READ_ONLY_OPS / UNLOCKED_OPS mode, the
// function).
package system
