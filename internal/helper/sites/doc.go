// Package sites is the account helper's operations from provision.py: the serve db, ports, routes, op_serve, op_site_log, op_migrate, checks, op_reset, seed files (seed_put is a helper.RegisterStream), watch_*, op_printers (lines 4032-4581); `tinyguy provision routes` (helper.RegisterCommand).
//
// Owner: the "helper-sites" unit (PORT.md). Each operation registers itself in an init function
// with helper.Register (the name, the Python's READ_ONLY_OPS / UNLOCKED_OPS mode, the
// function).
package sites
