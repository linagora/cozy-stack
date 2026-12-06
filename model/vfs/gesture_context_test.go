package vfs

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestFileGestureIsTransient(t *testing.T) {
	f := new(FileDoc)
	f.MarkCreationProof("private-proof")
	f.MarkGesture(Gesture{By: ByMember, Author: &Author{Email: "not-stored"}})
	clone := f.Clone().(*FileDoc)
	if clone.CreationProof() != "" || clone.Gesture().By != ByMember {
		t.Fatal("incorrect cloned write context")
	}
	raw, err := json.Marshal(f)
	if err != nil || strings.Contains(string(raw), "private-proof") || strings.Contains(string(raw), "not-stored") {
		t.Fatalf("stored write context: %s (%v)", raw, err)
	}
}
