package serve

import "errors"

// shlexSplit is Python's shlex.split(s, comments=comments): POSIX shell-like words. Single
// quotes keep everything; in double quotes a backslash escapes only " and \; outside
// quotes it escapes the next character; with comments, # starts a comment wherever a
// word could start or continue (shlex's commenters). The errors are shlex's ValueErrors.
func shlexSplit(s string, comments bool) ([]string, error) {
	var out []string
	var tok []rune
	inTok, quoted := false, false
	rs := []rune(s)
	isSpace := func(r rune) bool { return r == ' ' || r == '\t' || r == '\r' || r == '\n' }
	emit := func() {
		if inTok || quoted {
			out = append(out, string(tok))
		}
		tok, inTok, quoted = nil, false, false
	}
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		switch {
		case isSpace(c):
			emit()
		case comments && c == '#':
			// the rest of the line is a comment
			for i < len(rs) && rs[i] != '\n' {
				i++
			}
			emit()
		case c == '\'':
			quoted, inTok = true, true
			i++
			for ; i < len(rs) && rs[i] != '\''; i++ {
				tok = append(tok, rs[i])
			}
			if i >= len(rs) {
				return nil, errors.New("No closing quotation")
			}
		case c == '"':
			quoted, inTok = true, true
			i++
			for ; i < len(rs) && rs[i] != '"'; i++ {
				if rs[i] == '\\' {
					if i+1 >= len(rs) {
						return nil, errors.New("No closing quotation")
					}
					if rs[i+1] == '"' || rs[i+1] == '\\' {
						i++
					}
				}
				tok = append(tok, rs[i])
			}
			if i >= len(rs) {
				return nil, errors.New("No closing quotation")
			}
		case c == '\\':
			if i+1 >= len(rs) {
				return nil, errors.New("No escaped character")
			}
			i++
			inTok = true
			tok = append(tok, rs[i])
		default:
			inTok = true
			tok = append(tok, c)
		}
	}
	emit()
	return out, nil
}
