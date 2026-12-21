package apiv1

// Moving a coding chat to a copy: Claude Code's conversations for a project folder on
// the caller's own machine are uploaded and put where Claude Code keeps the copy's.
//
// POST /copies/{name}/chat-history (MCP import_chat_history) makes an upload address that
// works once, for ten minutes, for that copy and that person. PUT <address> with the
// gzipped tar of the folder as the body does the import: the body is too large for the
// JSON routes (MaxBody), so the dashboard hands it to Upload before it reads it, and the
// address stands for the token's holder (the caller of the route), who needn't send a
// token with the upload (curl sends none the agent could know).

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/dashboard"
	"github.com/treehousetim/tinyguy/internal/pyjson"
)

// UploadPath is where an upload address starts.
const UploadPath = "/api/v1/chat-import/"

// The upload's limits: how long an address lasts, the most bytes taken, how many
// addresses a person holds at once.
const (
	ChatUploadTTL = 10 * time.Minute
	ChatMaxUpload = 1 << 30
	chatPerPerson = 5
)

type chatTicket struct {
	c    *Ctx
	name string
	exp  time.Time
}

var (
	chatMu      sync.Mutex
	chatTickets = map[string]chatTicket{}
	chatNow     = time.Now
	// chatBase is the address the upload goes to, without a path (tests replace it).
	chatBase = func() string {
		if c, err := config.Load(); err == nil && c.DashboardFQDN() != "" {
			return "https://" + c.DashboardFQDN()
		}
		return "https://<this Tiny Guy's address>"
	}
)

// newTicket makes an upload address for c's copy name, or "" when c holds too many.
func newTicket(c *Ctx, name string) string {
	chatMu.Lock()
	defer chatMu.Unlock()
	now, held := chatNow(), 0
	for k, t := range chatTickets {
		switch {
		case now.After(t.exp):
			delete(chatTickets, k)
		case t.c.Login == c.Login:
			held++
		}
	}
	if held >= chatPerPerson {
		return ""
	}
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	k := hex.EncodeToString(b)
	chatTickets[k] = chatTicket{c, name, now.Add(ChatUploadTTL)}
	return k
}

// takeTicket is the ticket for the address, used up.
func takeTicket(token string) (chatTicket, bool) {
	chatMu.Lock()
	defer chatMu.Unlock()
	t, ok := chatTickets[token]
	delete(chatTickets, token)
	return t, ok && !chatNow().After(t.exp)
}

func chatHistory(c *Ctx, params map[string]string, body map[string]any) (int, any, error) {
	name := params["name"]
	items, _, _, err := mine(c)
	if err != nil {
		return 0, nil, err
	}
	if _, ok := items[name]; !ok {
		return 0, nil, Err(404, "not_found", "you have no copy called "+name)
	}
	token := newTicket(c, name)
	if token == "" {
		return 0, nil, Err(409, "conflict", "You hold too many upload addresses: use one or wait ten minutes.")
	}
	url := chatBase() + UploadPath + token
	return 201, pyjson.NewOrdered(
		"name", name,
		"upload_url", url,
		"method", "PUT",
		"expires_in", int(ChatUploadTTL/time.Second),
		"max_bytes", ChatMaxUpload,
		"send", "A gzipped tar of one folder of ~/.claude/projects on the machine where the chat ran: the folder "+
			"Claude Code named for the project's path (its conversations are the *.jsonl files in it).",
		"command", "COPYFILE_DISABLE=1 tar czf - -C ~/.claude/projects <that folder> | curl -fsS -T - "+url,
		"note", "The copy is a fresh clone: commits and changes on that machine that aren't on GitHub aren't in it. "+
			"Conversations can hold keys and other secrets that were pasted or printed in them. "+
			"Conversations already in the copy are left as they are, and then nothing is imported."), nil
}

// Upload answers PUT /api/v1/chat-import/<token>: the body (a gzipped tar), at most
// ChatMaxUpload bytes, is imported into the copy the address was made for.
func Upload(token string, body io.Reader, length int64) (int, any) {
	refuse := func(e *ApiError) (int, any) { return e.Status, e.Body() }
	t, ok := takeTicket(token)
	if !ok {
		return refuse(Err(404, "not_found", "This upload address isn't valid: it works once, for ten minutes."))
	}
	if length > ChatMaxUpload {
		return refuse(Err(413, "bad_request", "The upload is larger than an import takes."))
	}
	if err := os.MkdirAll(config.ChatSpool, 0o700); err != nil {
		return refuse(Err(500, "internal", "The upload folder can't be made."))
	}
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return refuse(Err(500, "internal", "No random numbers."))
	}
	file := hex.EncodeToString(b) + ".tgz"
	p := filepath.Join(config.ChatSpool, file)
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return refuse(Err(500, "internal", "The upload can't be kept."))
	}
	defer os.Remove(p)
	n, err := io.Copy(f, io.LimitReader(body, ChatMaxUpload+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	switch {
	case err != nil:
		return refuse(Err(400, "bad_request", "The upload was cut off."))
	case n > ChatMaxUpload:
		return refuse(Err(413, "bad_request", "The upload is larger than an import takes."))
	case n == 0:
		return refuse(Err(400, "bad_request", "The upload is empty."))
	}
	r, err := t.c.Helper(map[string]any{"op": "chat_import", "name": t.name, "file": file})
	if err != nil {
		var ae *ApiError
		if errors.As(err, &ae) {
			return refuse(ae)
		}
		return refuse(Err(500, "internal", err.Error()))
	}
	return 200, t.c.Answer(r, "ok", "error")
}

func chatResume(c *Ctx, params map[string]string, body map[string]any) (int, any, error) {
	r, err := c.Helper(map[string]any{"op": "chat_resume", "name": params["name"], "session": str(body["session"]),
		"restart": body["restart"] == true})
	if err != nil {
		return 0, nil, err
	}
	return 200, c.Answer(r, "ok"), nil
}

func registerChat() {
	MustAdd(Route{Method: "POST", Path: "/copies/{name}/chat-history", Scope: "control", MCP: "import_chat_history",
		Summary: "Move a coding chat to this copy: returns an upload address (works once, ten minutes). PUT the " +
			"gzipped tar of the chat's folder of ~/.claude/projects to it (the command is in the answer); " +
			"`claude --resume` in the copy then lists the conversations; the answer's conversations (id, title, time) " +
			"are for resume_chat. Make the copy first with create_copy and wait for it to be cloned.",
		Fn: chatHistory})
	MustAdd(Route{Method: "POST", Path: "/copies/{name}/resume", Scope: "control", MCP: "resume_chat",
		Summary: "Make the copy's Claude resume one conversation (an id from import_chat_history's conversations) " +
			"the next time it starts, once, in place of the most recent one. With restart: true and Remote Control " +
			"on, that Claude is restarted now, which ends the work in it.",
		Body: []Field{
			{"session", "string", true, "the conversation's id"},
			{"restart", "boolean", false, "restart the copy's Claude now (default: wait for its next start)"},
		}, Fn: chatResume})
	dashboard.APIUpload = Upload
}
