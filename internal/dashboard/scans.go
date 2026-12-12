package dashboard

import (
	"errors"
	"log/slog"
	"net/url"
	"strings"

	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/scans"
)

// Kept scans (internal/scans): each person's last scans.Keep scans, kept by POST /api/scan.
//
//	GET  /api/scans                  the person's own, newest first, and whether they are an admin
//	GET  /api/scans?all=1            admins: everyone's, each with its login and folder
//	GET  /api/scans/<name>           download one of the person's own
//	GET  /api/scans/<folder>/<name>  admins: download anyone's
//	POST /api/scans/delete           {name} the person's own; {name, folder} admins: anyone's
//
// /api/scan and /api/scans are RealIdentityPaths: an admin viewing the dashboard as someone
// scans, sees and deletes as themselves, so a scan is kept for the person who made it.

// ScanSave keeps a scan (scans.Save; tests replace it).
var ScanSave = scans.Save

func (r *Routes) scanRoutes() {
	r.S.GET("/api/scans", scanList)
	r.S.GETPrefix("/api/scans/", scanDownload)
	r.S.POST("/api/scans/delete", scanDelete)
}

func noScan(c *Ctx) { c.JSON(map[string]any{"ok": false, "error": "no such scan"}, 404) }

func scanFail(c *Ctx, err error) {
	if errors.Is(err, scans.ErrName) {
		noScan(c)
		return
	}
	slog.Error("kept scans", "error", err)
	c.JSON(map[string]any{"ok": false, "error": "the kept scans can't be read: " + err.Error()}, 500)
}

func scanRow(s scans.Scan, me string) *pyjson.Ordered {
	o := pyjson.NewOrdered("name", s.Name, "size", s.Size, "time", s.Time, "format", s.Format)
	if s.Folder != "" {
		o.Set("login", s.Login)
		o.Set("folder", s.Folder)
		o.Set("mine", s.Folder == me)
	}
	return o
}

func scanList(c *Ctx) {
	q, _ := url.ParseQuery(c.R.URL.RawQuery)
	all := q.Has("all")
	if all && !adminsOnly(c) {
		return
	}
	me := scans.Folder(c.Login())
	var list []scans.Scan
	var err error
	if all {
		list, err = scans.All()
	} else if me != "" {
		list, err = scans.List(me)
	}
	if err != nil {
		scanFail(c, err)
		return
	}
	rows := []any{}
	for _, s := range list {
		rows = append(rows, scanRow(s, me))
	}
	c.JSON(orderedOK("scans", rows, "keep", scans.Keep, "admin", c.admin()), 200)
}

func scanDownload(c *Ctx) {
	parts := strings.Split(strings.TrimPrefix(c.Path, "/api/scans/"), "/")
	for i, p := range parts {
		u, err := url.PathUnescape(p)
		if err != nil {
			noScan(c)
			return
		}
		parts[i] = u
	}
	var folder, name string
	switch len(parts) {
	case 1:
		folder, name = scans.Folder(c.Login()), parts[0]
	case 2:
		if !adminsOnly(c) {
			return
		}
		folder, name = parts[0], parts[1]
	default:
		noScan(c)
		return
	}
	if !scans.NameRE.MatchString(name) || !scans.ValidFolder(folder) {
		noScan(c)
		return
	}
	data, ctype, err := scans.Open(folder, name)
	if err != nil {
		scanFail(c, err)
		return
	}
	c.Send(200, data, ctype, map[string]string{"Content-Disposition": `attachment; filename="` + name + `"`})
}

func scanDelete(c *Ctx) {
	body, ok := c.JSONBody(4096)
	if !ok {
		return
	}
	me := scans.Folder(c.Login())
	folder, name := bstr(body, "folder"), bstr(body, "name")
	if folder == "" {
		folder = me
	} else if folder != me && !adminsOnly(c) {
		return
	}
	if !scans.NameRE.MatchString(name) || !scans.ValidFolder(folder) {
		noScan(c)
		return
	}
	if err := scans.Delete(folder, name); err != nil {
		scanFail(c, err)
		return
	}
	if folder != me {
		Audit("scan delete " + scans.Login(folder) + "/" + name + " by=" + c.Login())
	}
	c.JSON(map[string]any{"ok": true}, 200)
}
