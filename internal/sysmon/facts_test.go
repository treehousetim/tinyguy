package sysmon

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/pyjson"
)

func TestSoftwareFactsKeptUntilTheirFilesChange(t *testing.T) {
	d := t.TempDir()
	status, lists := filepath.Join(d, "status"), filepath.Join(d, "lists")
	os.WriteFile(status, []byte("a"), 0o644)
	os.Mkdir(lists, 0o755)
	oldFiles, oldRead := SoftwareFiles, softwareRead
	reads := 0
	SoftwareFiles = func() []string { return []string{status, lists, filepath.Join(d, "missing")} }
	softwareRead = func() *pyjson.Ordered { reads++; return pyjson.NewOrdered("n", reads) }
	t.Cleanup(func() { SoftwareFiles, softwareRead = oldFiles, oldRead; ForgetFacts() })
	ForgetFacts()

	get := func() any { v, _ := keptSoftwareFacts().Get("n"); return v }
	if get() != 1 || get() != 1 || reads != 1 {
		t.Fatal("kept while unchanged", reads)
	}
	// A package installed: dpkg's status changes.
	os.WriteFile(status, []byte("ab"), 0o644)
	if get() != 2 || get() != 2 {
		t.Fatal("status changed", reads)
	}
	// apt update: a file in the lists folder is replaced.
	future := time.Now().Add(time.Minute)
	os.Chtimes(lists, future, future)
	if get() != 3 {
		t.Fatal("lists changed", reads)
	}
	// A file that appears counts as a change.
	os.WriteFile(filepath.Join(d, "missing"), nil, 0o644)
	if get() != 4 {
		t.Fatal("file appeared", reads)
	}
	// SoftwareEvery: read again even with nothing changed.
	swMu.Lock()
	swAt = swAt.Add(-SoftwareEvery)
	swMu.Unlock()
	if get() != 5 {
		t.Fatal("after SoftwareEvery", reads)
	}
	// ForgetFacts (updates installed) drops them too.
	ForgetFacts()
	if get() != 6 {
		t.Fatal("after ForgetFacts", reads)
	}
}
