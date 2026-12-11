// Package pluginops is the account helper's operations from provision.py: save_plugins_config ... _call_session (lines 1707-2061): plugins_* ops, plugin_call, plugin_file.
//
// Owner: the "plugins" unit (PORT.md). Each operation registers itself in an init function
// with helper.Register (the name, the Python's READ_ONLY_OPS / UNLOCKED_OPS mode, the
// function).
package pluginops
