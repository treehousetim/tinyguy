package errorlog

import "testing"

// Python's \b is Unicode-aware: a letter in any script is a word character.
func TestHasWordUnicodeBoundary(t *testing.T) {
	cases := []struct {
		s    string
		want bool
	}{
		{"ERROR: boom", true},
		{"[x] ERROR", true},
		{"ÉERROR boom", false},
		{"ERRORé boom", false},
		{"ERRORS", false},
		{"_ERROR", false},
		{"ÉERROR then ERROR", true},
		{"", false},
	}
	for _, c := range cases {
		if got := HasWord(c.s, "ERROR"); got != c.want {
			t.Errorf("HasWord(%q) = %v, want %v", c.s, got, c.want)
		}
	}
}

func TestSearchAtWordFPMKilled(t *testing.T) {
	cases := []struct {
		s    string
		want bool
	}{
		{"[pool www] child 12 exited on signal 9 (SIGKILL)", true},
		{"[pool www] child 12, script '/x.php' (request: \"GET /\") execution timed out, terminating", true},
		{"[pool www] child 12, script '/x.php', terminating", true},
		{"[pool www] Échild 12 exited on signal 9", false},
		{"[pool www] xchild 12 exited on signal 9", false},
	}
	for _, c := range cases {
		if got := SearchAtWord(fpmKilledRE, c.s); got != c.want {
			t.Errorf("SearchAtWord(%q) = %v, want %v", c.s, got, c.want)
		}
	}
}
