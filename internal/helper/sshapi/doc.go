// Package sshapi is the account helper's operations from provision.py: ssh_should, ssh_sync, _ssh_host, the API token ops and the SSH key ops (lines 5427-5622); ssh_sync also runs at start (helper.OnStart).
//
// Owner: the "ssh-api" unit (PORT.md). Each operation registers itself in an init function
// with helper.Register (the name, the Python's READ_ONLY_OPS / UNLOCKED_OPS mode, the
// function).
package sshapi
