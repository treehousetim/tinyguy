// Package serve ports lib/tinyguy/serve.py: a copy's dev site: the recipe (.tinyguy.toml
// or detected), ports, start/stop as the person (tinyguy-serve@.service), env, checks,
// seed data, errors. Commands: `tinyguy serve start|stop|env|check|prompt|errors ...`.
// Person-side functions it registers (person.Register): "provision.u_copies",
// "provision.u_checks", "provision.u_seed_declared", "provision.u_recipe",
// "provision.u_copy_facts", "provision.u_doppler_refs", "provision.u_secret_decls",
// "provision.u_grant_containers" (provision.py's u_* that call serve).
//
// Owner: the "serve-render" unit (PORT.md).
package serve
