package copies

// Importing a project's Claude Code conversations into a copy: the dashboard keeps the
// upload in config.ChatSpool; here it is handed to the person in a folder only they can
// open, and unpacked as them (internal/cleanup, chatimport.go).

import (
	"io"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
	"time"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

func init() {
	helper.Register("chat_import", helper.Unlocked, opChatImport)
}

// chatOwn is a file the dashboard keeps: 32 hex digits and .tgz.
var chatOwn = regexp.MustCompile(`^[0-9a-f]{32}\.tgz$`)

// Seams: chown (tests aren't root), the account's ids, and the folder the hand-over
// folder is made in.
var (
	chown      = os.Chown
	chatTmp    = "/var/tmp"
	accountIDs = func(unix string) (int, int, error) {
		pw, err := pwd.ByName(unix)
		return pw.UID, pw.GID, err
	}
)

// opChatImport imports the upload req.file (a name in config.ChatSpool) as conversations
// of the person's copy req.name.
func opChatImport(h *helper.Helper, req helper.Request) (any, error) {
	u, p, _, err := myCopy(h, req)
	if err != nil {
		return nil, err
	}
	file := filepath.Base(req.Str("file"))
	if !chatOwn.MatchString(file) {
		return nil, helper.Refused("that isn't an upload")
	}
	if p.RemovedAt != 0 {
		return nil, helper.Refusedf("%s is removed: select Keep to use it again", p.Name)
	}
	if h.DryRun {
		return helper.Ok("name", p.Name, "sessions", 0, "files", 0, "folder", "", "notes", []string{}), nil
	}
	hm, err := home(h, u.Unix)
	if err != nil {
		return nil, err
	}
	kinds, err := h.Kinds(u.Unix, []string{filepath.Join(hm, "projects", p.Name), filepath.Join(hm, "projects", ".cloning-"+p.Name)})
	if err != nil {
		return nil, err
	}
	switch {
	case len(kinds) < 2 || kinds[0] != "dir":
		return nil, helper.Refusedf("you have no ~/projects/%s yet: wait until it is cloned", p.Name)
	case kinds[1] != "":
		return nil, helper.Refusedf("%s is being cloned: import its conversations after", p.Name)
	}
	uid, gid, err := accountIDs(u.Unix)
	if err != nil {
		return nil, err
	}
	// root opens only the dashboard's file, as a file (never a link), and writes only in a
	// folder it made
	src, err := os.OpenFile(filepath.Join(config.ChatSpool, file), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, helper.Refused("the upload isn't there")
	}
	defer src.Close()
	if fi, err := src.Stat(); err != nil || !fi.Mode().IsRegular() {
		return nil, helper.Refused("that isn't an upload")
	}
	dir, err := os.MkdirTemp(chatTmp, "tg-chat-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	if err := chown(dir, uid, gid); err != nil {
		return nil, err
	}
	dst := filepath.Join(dir, "archive.tgz")
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	_, err = io.Copy(out, src)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = chown(dst, uid, gid)
	}
	if err != nil {
		return nil, err
	}
	a, err := call(u.Unix, "cleanup.u_chat_import", 600*time.Second, hm, p.Name, dst)
	if err != nil {
		return nil, err
	}
	if !pystr.Truthy(a.get("ok")) {
		return nil, helper.Refused(pystr.Str(a.get("error")))
	}
	return a.into(helper.Ok("name", p.Name)), nil
}

func init() {
	helper.Register("chat_resume", helper.Changes, opChatResume)
}

// opChatResume makes the next start of the copy's Claude resume the conversation req.session
// once (internal/cleanup, UResumeSet). With req.restart, and Remote Control on, that Claude
// is restarted now: the work in it ends. Without Remote Control on there is nothing that
// restarts it by itself, and the answer says so.
func opChatResume(h *helper.Helper, req helper.Request) (any, error) {
	u, p, _, err := myCopy(h, req)
	if err != nil {
		return nil, err
	}
	id := req.Str("session")
	if p.RemovedAt != 0 {
		return nil, helper.Refusedf("%s is removed: select Keep to use it again", p.Name)
	}
	if h.DryRun {
		return helper.Ok("name", p.Name, "session", id, "restarted", false), nil
	}
	hm, err := home(h, u.Unix)
	if err != nil {
		return nil, err
	}
	a, err := call(u.Unix, "cleanup.u_resume_set", 60*time.Second, hm, p.Name, id)
	if err != nil {
		return nil, err
	}
	if !pystr.Truthy(a.get("ok")) {
		return nil, helper.Refused(pystr.Str(a.get("error")))
	}
	out := helper.Ok("name", p.Name, "session", id, "restarted", false)
	if !req.Bool("restart") {
		return out.Set("note", "It is resumed the next time the copy's Claude starts: Restart on the copy's card, or restart: true."), nil
	}
	kinds, err := h.Kinds(u.Unix, []string{filepath.Join(hm, ".config", "tinyguy", "rc", p.Name)})
	if err != nil {
		return nil, err
	}
	if len(kinds) < 1 || kinds[0] != "file" {
		return out.Set("note", "Remote Control is off for this copy, so nothing restarts its Claude by itself: "+
			"turn Remote Control on, or restart Claude from the Agents tab. It is resumed when it starts."), nil
	}
	if _, err := rcOp(h, reqWith(req, "op", "rc", "name", p.Name, "on", "restart")); err != nil {
		return nil, err
	}
	return out.Set("restarted", true), nil
}
