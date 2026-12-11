package helper

func init() {
	Register("my_list", ReadOnly, opMyList)
}

// opMyList is their list. Before any admin is on the user list, the machine's owner works
// as the machine account (users.Decide), and gets its list.
func opMyList(h *Helper, req Request) (any, error) {
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	reg, err := h.Registry()
	if err != nil {
		return nil, err
	}
	unix := ""
	if u := reg.ByLogin(req.Str("login")); u != nil && u.Status == "active" {
		unix = u.Unix
	} else if !reg.HasActiveAdmin() {
		unix = c.AdminAccount
	} else {
		return nil, Refused("finish the account step first")
	}
	l, err := h.List(unix)
	if err != nil {
		return nil, err
	}
	out := Ok()
	d := l.Dict()
	for _, k := range d.Keys() {
		v, _ := d.Get(k)
		out.Set(k, v)
	}
	return out, nil
}
