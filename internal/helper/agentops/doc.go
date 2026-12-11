// Package agentops is the account helper's operations from provision.py: ensure_claude ... op_agent_prompt (lines 999-1706): the agents settings ops, the per-person agent installs, agent windows (agent_list/start/screen/prompt), agents_status/session/close/signin_link.
//
// Owner: the "agents" unit (PORT.md). Each operation registers itself in an init function
// with helper.Register (the name, the Python's READ_ONLY_OPS / UNLOCKED_OPS mode, the
// function).
package agentops
