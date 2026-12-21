// Settings → MCP (needs accounts.js: $, el; sshguide.js: sshCode): how to add this Tiny Guy's MCP server to a
// coding agent, with the server's name made from this machine's address (each Tiny Guy needs its own name) and
// the commands for each agent filled in. A token comes from Settings → Personal → API tokens: the page never
// asks for one, so the commands hold a placeholder for it.
"use strict";
(() => {
  const input = $("#mcp-name");
  if (!input) return;
  const url = `${location.protocol}//${location.host}/mcp`;
  // tinyguy.example.com -> tinyguy-example-com: letters, digits and dashes, which every agent takes.
  const clean = (s) => s.replace(/[^A-Za-z0-9_-]+/g, "-").replace(/^-+|-+$/g, "");
  const host = location.hostname.replace(/^tinyguy\./, "");
  const fallback = clean(`tinyguy-${host}`) || "tinyguy";
  input.value = fallback;
  $("#mcp-url").textContent = url;
  const box = $("#mcp-guides");

  const draw = () => {
    const name = clean(input.value) || fallback;
    const claude = `claude mcp add --scope user --transport http ${name} ${url} \\\n  --header "Authorization: Bearer tg_…"`;
    const codex = `[mcp_servers.${name}]\nurl = "${url}"\nbearer_token_env_var = "TINYGUY_TOKEN"`;
    const cursor = JSON.stringify({ mcpServers: { [name]: { url, headers: { Authorization: "Bearer tg_…" } } } }, null, 2);
    const desktop = JSON.stringify({ mcpServers: { [name]: { command: "npx",
      args: ["-y", "mcp-remote", url, "--header", "Authorization:${TINYGUY_AUTH}"],
      env: { TINYGUY_AUTH: "Bearer tg_…" } } } }, null, 2);
    const section = (title, ...kids) => el("div", {}, el("h3", { text: title }), ...kids);
    box.replaceChildren(
      section("Claude Code", el("p", { class: "muted", text: "Run it in a terminal on your computer, then check it with:" }),
        sshCode(claude, "the Claude Code command"), sshCode("claude mcp list", "the check command")),
      section("Codex CLI", el("p", { class: "muted", text: "In ~/.codex/config.toml, with the token in an environment variable:" }),
        sshCode(codex, "the Codex CLI settings"), sshCode("export TINYGUY_TOKEN=tg_…", "the token variable")),
      section("Cursor", el("p", { class: "muted", text: "In ~/.cursor/mcp.json:" }), sshCode(cursor, "the Cursor settings")),
      section("Claude Desktop", el("p", { class: "muted", text: "In claude_desktop_config.json (Settings → Developer → Edit Config); it needs Node.js. " +
        "Restart Claude Desktop after." }), sshCode(desktop, "the Claude Desktop settings")),
      el("p", { class: "muted", text: "Replace tg_… with your token. Your computer must be on this machine's tailnet." }));
  };
  input.addEventListener("input", draw);
  draw();
})();
