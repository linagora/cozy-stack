package vfs

import (
	"errors"
	"os"
	"testing"
)

type dirByIDIndexer struct {
	Indexer
	err error
}

func (d dirByIDIndexer) DirByID(string) (*DirDoc, error) {
	if d.err != nil {
		return nil, d.err
	}
	return &DirDoc{Type: "directory", Fullpath: "/Drives/Shared"}, nil
}

func TestFilePatherKeepsReadErrorsApartFromMissingParents(t *testing.T) {
	doc := &FileDoc{DirID: "parent", DocName: "foo.txt"}

	readErr := errors.New("couchdb unavailable")
	fp := NewFilePatherWithCache(dirByIDIndexer{err: readErr})
	if _, err := fp.FilePath(doc); !errors.Is(err, readErr) {
		t.Errorf("read error: got %v, want %v", err, readErr)
	}

	fp = NewFilePatherWithCache(dirByIDIndexer{err: os.ErrNotExist})
	if _, err := fp.FilePath(doc); !errors.Is(err, ErrParentDoesNotExist) {
		t.Errorf("missing parent: got %v, want %v", err, ErrParentDoesNotExist)
	}

	fp = NewFilePatherWithCache(dirByIDIndexer{})
	if p, err := fp.FilePath(doc); err != nil || p != "/Drives/Shared/foo.txt" {
		t.Errorf("existing parent: got %q, %v", p, err)
	}
}
