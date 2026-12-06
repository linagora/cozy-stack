package driveevents

import "testing"

func TestFolderEventsChooseTheDeepestMatchingDrive(t *testing.T) {
	roots := map[string]string{"a": "/a", "b": "/a/b"}
	for path, want := range map[string]string{"/a/b/c": "b", "/a/bb/c": "a", "/about/file": ""} {
		if got := driveAt(roots, path); got != want {
			t.Errorf("%s: %q, want %q", path, got, want)
		}
	}
}
