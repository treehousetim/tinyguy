package dashboard

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/markdown"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

// DocHead is the /docs pages' head and header: the stylesheet, the ☰ menu (nav.js) and the
// profile button.
const DocHead = "<link rel=stylesheet href=/style.css><script src=/nav.js defer></script>" +
	"<body class=page><header class=top>" +
	"<button type=button class='icon-btn nav-btn' id=nav-btn aria-label=Menu aria-expanded=false aria-controls=nav-drawer>" +
	"<svg viewBox='0 0 24 24' aria-hidden=true><rect x=3 y=4 width=18 height=13 rx=2 />" +
	"<path d='M8 21h8M12 17v4M7 9l3 2-3 2M12 13h4'/></svg></button>" +
	"<a class=brand href=/ title=Dashboard aria-label='tinyguy: dashboard'><span>tinyguy</span></a>" +
	"<div class=who id=who></div></header>"

const docMeta = "<!doctype html><meta charset=utf-8><meta name=viewport content='width=device-width,initial-scale=1,viewport-fit=cover'>" +
	"<meta name=color-scheme content='light dark'>"

// DocsDir is this checkout's documentation (docs/*.md).
func DocsDir() string { return filepath.Join(config.RepoRoot, "docs") }

// docTitle is a Markdown file's first "# " heading (without backticks), or its name.
func docTitle(f string) string {
	b, _ := os.ReadFile(f)
	for _, line := range pystr.SplitLines(string(b), false) {
		if strings.HasPrefix(line, "# ") {
			return pystr.Strip(strings.ReplaceAll(line[2:], "`", ""))
		}
	}
	return strings.TrimSuffix(filepath.Base(f), filepath.Ext(f))
}

// docsIndex is /docs: this Tiny Guy's documentation (docs/*.md), each rendered at
// /docs/<name>.
func docsIndex(c *Ctx) {
	files, _ := filepath.Glob(filepath.Join(DocsDir(), "*.md"))
	sort.Strings(files)
	var items strings.Builder
	for _, f := range files {
		stem := strings.TrimSuffix(filepath.Base(f), ".md")
		items.WriteString("<li><a href='/docs/" + strings.ToLower(stem) + "'>" + HTMLEscape(docTitle(f)) + "</a></li>")
	}
	page := docMeta + "<title>Docs · tinyguy</title>" + DocHead +
		"<main class='doc'><article class='md'><h1>Documentation</h1>" +
		"<ul>" + items.String() + "</ul></article></main>"
	c.Send(200, []byte(page), "text/html; charset=utf-8", nil)
}

var docPathRE = regexp.MustCompile(`^/docs/([a-z0-9-]+)/?$`)

// docPage is /docs/<name>: docs/<NAME>.md (only files in docs/), rendered; anything else
// under /docs/ is a static file.
func docPage(c *Ctx) {
	m := docPathRE.FindStringSubmatch(c.Path)
	if m == nil {
		c.ServeStatic(c.Path)
		return
	}
	f := filepath.Join(DocsDir(), strings.ToUpper(m[1])+".md")
	if st, err := os.Stat(f); err != nil || !st.Mode().IsRegular() {
		c.NotFound()
		return
	}
	doc(c, f, docTitle(f))
}

// doc is a Markdown doc from this repository, rendered (internal/markdown).
func doc(c *Ctx, f, title string) {
	text, err := os.ReadFile(f)
	if err != nil {
		c.NotFound()
		return
	}
	page := docMeta + "<title>" + title + " · tinyguy</title>" + DocHead +
		"<main class='doc'><article class='md'>" + markdown.Render(string(text)) + "</article></main>"
	c.Send(200, []byte(page), "text/html; charset=utf-8", nil)
}

// adminPart is one of settings.html's admin parts.
var adminPart = regexp.MustCompile(`(?s)<!-- admin -->.*?<!-- /admin -->\n?`)

// settingsPage is settings.html. For anyone but an admin, without its admin parts (each
// between <!-- admin --> and <!-- /admin -->): the tabs, the System tabs' sections and
// their scripts, so a member's page is the Personal section alone.
func settingsPage(c *Ctx) {
	body, err := os.ReadFile(filepath.Join(c.S.Static, "settings.html"))
	if err != nil {
		c.NotFound()
		return
	}
	if !c.admin() {
		body = adminPart.ReplaceAll(body, nil)
	}
	c.Send(200, body, "text/html; charset=utf-8", nil)
}

func init() {
	SettingsPage = settingsPage // its admin parts only for admins, whatever the address
}
