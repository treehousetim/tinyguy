package pprofenv

import "testing"

func TestCheck(t *testing.T) {
	for addr, ok := range map[string]bool{
		"127.0.0.1:6060": true, "[::1]:6060": true, "127.0.0.2:1": true,
		"0.0.0.0:6060": false, ":6060": false, "localhost:6060": false, "100.64.0.1:6060": false, "127.0.0.1": false,
	} {
		if err := Check(addr); (err == nil) != ok {
			t.Errorf("Check(%q) = %v, want ok %v", addr, err, ok)
		}
	}
}
