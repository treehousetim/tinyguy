package pystr

import (
	"reflect"
	"testing"
)

func TestSplitLines(t *testing.T) {
	got := SplitLines("a\nb\r\nc\rd\x0be", true)
	want := []string{"a\n", "b\r\n", "c\r", "d\x0b", "e"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%q", got)
	}
	if got := SplitLines("a\n\nb\n", false); !reflect.DeepEqual(got, []string{"a", "", "b"}) {
		t.Fatalf("%q", got)
	}
	if got := SplitLines("", true); len(got) != 0 {
		t.Fatalf("%q", got)
	}
}

func TestSpaceAndSlices(t *testing.T) {
	if !IsSpace(0x1c) || !IsSpace(0xa0) || IsSpace('a') {
		t.Fatal("isspace")
	}
	if Strip("\x1f a b  ") != "a b" {
		t.Fatal("strip")
	}
	if Head("héllo", 2) != "hé" || Tail("héllo", 4) != "éllo" || Len("hé") != 2 {
		t.Fatal("slices")
	}
}
