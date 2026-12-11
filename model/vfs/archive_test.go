package vfs

import (
	"archive/zip"
	"bytes"
	"io"
	"mime"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAddPageToName(t *testing.T) {
	name := addPageToName("driving licence.pdf", 2)
	require.Equal(t, "driving licence (2).pdf", name)
}

func TestZipNameComponent(t *testing.T) {
	for original, expected := range map[string]string{
		"LPT10 – 東京.txt": "LPT10 – 東京.txt",
		"Nul .txt":       "%4Eul .txt",
		"com¹":           "%63om¹",
		"CONOUT$":        "%43ONOUT$",
		"end. ":          "end%2E%20",
		"..":             "%2E%2E",
		"a\t<>:\"/\\|?*": "a%09%3C%3E%3A%22%2F%5C%7C%3F%2A",
	} {
		require.Equal(t, expected, zipNameComponent(original), "original: %q", original)
	}
}

// archiveTestFS is an in-memory VFS with just what Archive.Serve needs.
type archiveTestFS struct {
	VFS
	children map[string][]interface{}
	contents map[string]string
}

type archiveTestIterator struct {
	children []interface{}
}

func (it *archiveTestIterator) Next() (*DirDoc, *FileDoc, error) {
	if len(it.children) == 0 {
		return nil, nil, ErrIteratorDone
	}
	child := it.children[0]
	it.children = it.children[1:]
	if d, ok := child.(*DirDoc); ok {
		return d, nil, nil
	}
	return nil, child.(*FileDoc), nil
}

type archiveTestFile struct {
	*bytes.Reader
}

func (f archiveTestFile) Write(p []byte) (int, error) { return 0, os.ErrInvalid }
func (f archiveTestFile) Close() error                { return nil }

func (fs *archiveTestFS) DirIterator(doc *DirDoc, opts *IteratorOptions) DirIterator {
	return &archiveTestIterator{children: fs.children[doc.DocID]}
}

func (fs *archiveTestFS) OpenFile(doc *FileDoc) (File, error) {
	return archiveTestFile{bytes.NewReader([]byte(fs.contents[doc.DocID]))}, nil
}

func TestArchiveServeAllow(t *testing.T) {
	infected := &AntivirusScan{Status: AVStatusInfected}
	dir := &DirDoc{DocID: "dir", DocName: "photos", Fullpath: "/photos"}
	sub := &DirDoc{DocID: "sub", DocName: "sub", Fullpath: "/photos/sub"}
	clean := &FileDoc{DocID: "clean", DocName: "clean.txt"}
	bad := &FileDoc{DocID: "bad", DocName: "bad.txt", AntivirusScan: infected}
	deepClean := &FileDoc{DocID: "deep-clean", DocName: "deep-clean.txt"}
	deepBad := &FileDoc{DocID: "deep-bad", DocName: "deep-bad.txt", AntivirusScan: infected}
	topBad := &FileDoc{DocID: "top-bad", DocName: "top-bad.txt", AntivirusScan: infected}
	fs := &archiveTestFS{
		children: map[string][]interface{}{
			"dir": {clean, bad, sub},
			"sub": {deepBad, deepClean},
		},
		contents: map[string]string{
			"clean":      "clean content",
			"bad":        "bad content",
			"deep-clean": "deep clean content",
			"deep-bad":   "deep bad content",
			"top-bad":    "top bad content",
		},
	}

	serve := func(allow func(*FileDoc) bool) map[string]string {
		a := &Archive{
			Name: "archive",
			entries: []ArchiveEntry{
				{root: "/photos", Dir: dir},
				{root: "/top-bad.txt", File: topBad},
			},
		}
		w := httptest.NewRecorder()
		require.NoError(t, a.Serve(fs, w, allow))
		body := w.Body.Bytes()
		zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
		require.NoError(t, err)
		files := map[string]string{}
		for _, f := range zr.File {
			r, err := f.Open()
			require.NoError(t, err)
			content, err := io.ReadAll(r)
			require.NoError(t, err)
			require.NoError(t, r.Close())
			files[f.Name] = string(content)
		}
		return files
	}

	t.Run("NoFilter", func(t *testing.T) {
		require.Equal(t, map[string]string{
			"archive/photos/":                   "",
			"archive/photos/clean.txt":          "clean content",
			"archive/photos/bad.txt":            "bad content",
			"archive/photos/sub/":               "",
			"archive/photos/sub/deep-bad.txt":   "deep bad content",
			"archive/photos/sub/deep-clean.txt": "deep clean content",
			"archive/top-bad.txt":               "top bad content",
		}, serve(nil))
	})

	t.Run("SkipInfectedFiles", func(t *testing.T) {
		allow := func(f *FileDoc) bool {
			return f.AntivirusScan == nil || f.AntivirusScan.Status != AVStatusInfected
		}
		require.Equal(t, map[string]string{
			"archive/photos/":                   "",
			"archive/photos/clean.txt":          "clean content",
			"archive/photos/sub/":               "",
			"archive/photos/sub/deep-clean.txt": "deep clean content",
		}, serve(allow))
	})
}

func (fs *archiveTestFS) DirOrFileByPath(name string) (*DirDoc, *FileDoc, error) {
	return &DirDoc{DocID: "dir", DocName: "photos", Fullpath: "/photos"}, nil, nil
}

func TestArchiveServeEntryNames(t *testing.T) {
	t.Setenv("GODEBUG", "zipinsecurepath=0")
	dir := &DirDoc{DocID: "dir", DocName: "photos", Fullpath: "/photos"}
	top := &FileDoc{DocID: "top", DocName: "top.txt"}
	photos := &FileDoc{DocID: "photos", DocName: "photos"}
	summer := &DirDoc{DocID: "summer", DocName: "Été : 2026", Fullpath: "/Été : 2026"}
	fs := &archiveTestFS{children: map[string][]interface{}{
		"dir": {&FileDoc{DocID: "a", DocName: "a.txt"}},
		"summer": {
			&FileDoc{DocName: `Q\4.pdf`},
			&FileDoc{DocName: "Q%5C4.pdf"},
			&FileDoc{DocName: "Q-4.pdf"},
		},
	}}
	dirEntry := ArchiveEntry{root: "/photos", Dir: dir}

	for _, tc := range []struct {
		name     string
		archive  *Archive
		expected []string
	}{
		{"SameName", &Archive{Name: "photos", entries: []ArchiveEntry{dirEntry}},
			[]string{"photos/", "photos/a.txt"}},
		{"SameNameWithTrailingSlash", &Archive{Name: "photos", Files: []string{"/photos/"}},
			[]string{"photos/", "photos/a.txt"}},
		{"OtherName", &Archive{Name: "files", entries: []ArchiveEntry{dirEntry}},
			[]string{"files/photos/", "files/photos/a.txt"}},
		{"SeveralEntries", &Archive{Name: "photos", entries: []ArchiveEntry{dirEntry, {root: "/top.txt", File: top}}},
			[]string{"photos/photos/", "photos/photos/a.txt", "photos/top.txt"}},
		{"SingleFile", &Archive{Name: "photos", entries: []ArchiveEntry{{root: "/photos", File: photos}}},
			[]string{"photos/photos"}},
		{"PunctuationInMatchingFolder", &Archive{Name: summer.DocName, entries: []ArchiveEntry{{root: summer.Fullpath, Dir: summer}}},
			[]string{"Été %3A 2026/", "Été %3A 2026/Q%5C4.pdf", "Été %3A 2026/Q%255C4.pdf", "Été %3A 2026/Q-4.pdf"}},
		{"PunctuationInTitle", &Archive{Name: `Reports\Q4`, entries: []ArchiveEntry{dirEntry, {root: "/top.txt", File: top}}},
			[]string{"Reports%5CQ4/photos/", "Reports%5CQ4/photos/a.txt", "Reports%5CQ4/top.txt"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			require.NoError(t, tc.archive.Serve(fs, w, nil))
			_, params, err := mime.ParseMediaType(w.Header().Get("Content-Disposition"))
			require.NoError(t, err)
			require.Equal(t, tc.archive.Name+".zip", params["filename"])
			body := w.Body.Bytes()
			zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
			require.NoError(t, err)
			names := []string{}
			for _, f := range zr.File {
				names = append(names, f.Name)
			}
			require.Equal(t, tc.expected, names)
		})
	}
}
