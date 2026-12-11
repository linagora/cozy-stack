package vfs

import (
	"archive/zip"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/labstack/echo/v4"
)

// ZipMime is the content-type for zip archives
const ZipMime = "application/zip"

// Archive is the data to create a zip archive
type Archive struct {
	Name   string   `json:"name"`
	Secret string   `json:"-"`
	IDs    []string `json:"ids"`
	Files  []string `json:"files"`
	Pages  []Page   `json:"pages"`

	// archiveEntries cache
	entries []ArchiveEntry
}

type Page struct {
	ID   string `json:"id"`
	Page int    `json:"page"`
}

// ArchiveEntry is an utility struct to store a file or doc to be placed
// in the archive.
type ArchiveEntry struct {
	root string
	Dir  *DirDoc
	File *FileDoc
	Page int
}

var plusEscaper = strings.NewReplacer("+", "%20")

// ContentDisposition creates an HTTP header value for Content-Disposition
func ContentDisposition(disposition, filename string) string {
	// RFC2616 §2.2 - syntax of quoted strings
	escaped := strings.Map(func(r rune) rune {
		if r == 34 || r == 47 || r == 92 { // double quote, slash, and anti-slash
			return -1
		}
		if r > 32 && r < 127 {
			return r
		}
		return -1
	}, filename)
	if escaped == "" {
		escaped = "download"
	}
	if filename == escaped {
		return fmt.Sprintf(`%s; filename="%s"`, disposition, escaped)
	}
	// RFC5987 §3.2 - syntax of ext value
	encoded := url.QueryEscape(filename)
	encoded = plusEscaper.Replace(encoded)
	// RFC5987 §3.2.1 - syntax of regular and extended header value encoding
	return fmt.Sprintf(`%s; filename="%s"; filename*=UTF-8''%s`, disposition, escaped, encoded)
}

// GetEntries returns all files and folders in the archive as ArchiveEntry.
func (a *Archive) GetEntries(fs VFS) ([]ArchiveEntry, error) {
	if a.entries == nil {
		entries := make([]ArchiveEntry, 0, len(a.IDs)+len(a.Files)+len(a.Pages))
		for _, id := range a.IDs {
			d, f, err := fs.DirOrFileByID(id)
			if err != nil {
				return nil, err
			}
			var root string
			if d != nil {
				root = d.Fullpath
			} else {
				root, err = f.Path(fs)
				if err != nil {
					return nil, err
				}
			}
			entries = append(entries, ArchiveEntry{
				root: root,
				Dir:  d,
				File: f,
			})
		}
		for _, root := range a.Files {
			d, f, err := fs.DirOrFileByPath(root)
			if err != nil {
				return nil, err
			}
			// A path like "/Photos/" would make the directory "." in the zip
			root = filepath.Clean(root)
			entries = append(entries, ArchiveEntry{
				root: root,
				Dir:  d,
				File: f,
			})
		}
		for _, page := range a.Pages {
			f, err := fs.FileByID(page.ID)
			if err != nil {
				return nil, err
			}
			root, err := f.Path(fs)
			if err != nil {
				return nil, err
			}
			entries = append(entries, ArchiveEntry{
				root: root,
				File: f,
				Page: page.Page,
			})
		}

		a.entries = entries
	}

	return a.entries, nil
}

// Serve creates on the fly the zip archive and streams in a http response.
// When allow is not nil, it is called for every file put in the archive,
// including the files found inside the directories, and the files for which
// it returns false are left out of the archive.
func (a *Archive) Serve(fs VFS, w http.ResponseWriter, allow func(*FileDoc) bool) error {
	header := w.Header()
	header.Set(echo.HeaderContentType, ZipMime)
	header.Set(echo.HeaderContentDisposition,
		ContentDisposition("attachment", a.Name+".zip"))

	zw := zip.NewWriter(w)
	defer zw.Close()

	entries, err := a.GetEntries(fs)
	if err != nil {
		return err
	}

	prefix := ""
	singleRoot := len(entries) == 1 && entries[0].Dir != nil && entries[0].Dir.DocName == a.Name
	if a.Name != "" && !singleRoot {
		prefix = zipNameComponent(a.Name) + "/"
	}

	for _, entry := range entries {
		base := filepath.Dir(entry.root)
		err = walk(fs, entry.root, entry.Dir, entry.File, func(name string, dir *DirDoc, file *FileDoc, err error) error {
			if err != nil {
				return err
			}
			name, err = filepath.Rel(base, name)
			if err != nil {
				return fmt.Errorf("Invalid filepath <%s>: %s", name, err)
			}
			if file != nil && entry.Page > 0 {
				name = addPageToName(name, entry.Page)
			}
			// Rel returns "." for the VFS root, which has no name of its own.
			if name != "." {
				parts := strings.Split(filepath.ToSlash(name), "/")
				for i, part := range parts {
					parts[i] = zipNameComponent(part)
				}
				name = strings.Join(parts, "/")
			}
			name = prefix + name
			if dir != nil {
				_, err = zw.Create(name + "/")
				return err
			}
			if allow != nil && !allow(file) {
				return nil
			}
			header := &zip.FileHeader{
				Name:     name,
				Method:   zip.Deflate,
				Modified: file.UpdatedAt,
			}
			ze, err := zw.CreateHeader(header)
			if err != nil {
				return fmt.Errorf("Can't create zip entry <%s>: %s", name, err)
			}
			f, err := fs.OpenFile(file)
			if err != nil {
				return fmt.Errorf("Can't open file <%s>: %s", name, err)
			}
			defer f.Close()

			if entry.Page <= 0 {
				_, err = io.Copy(ze, f)
				return err
			}
			extracted, err := config.PDF().ExtractPage(f, entry.Page)
			if err != nil {
				return err
			}
			_, err = io.Copy(ze, extracted)
			return err
		}, 0)
		if err != nil {
			return err
		}
	}

	return nil
}

var windowsDeviceName = regexp.MustCompile(`(?i)^(CON(IN\$|OUT\$)?|PRN|AUX|NUL|(COM|LPT)[1-9¹²³]) *([.]|$)`)

// zipNameComponent escapes bytes that cannot be used in a Windows file name.
// Escaping '%' too keeps literal names distinct from their encoded siblings.
func zipNameComponent(name string) string {
	end := len(strings.TrimRight(name, " ."))
	device := windowsDeviceName.MatchString(name)
	var escaped strings.Builder
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c < ' ' || strings.IndexByte(`%<>:"/\|?*`, c) >= 0 || i >= end || (device && i == 0) {
			fmt.Fprintf(&escaped, "%%%02X", c)
		} else {
			escaped.WriteByte(c)
		}
	}
	return escaped.String()
}

// ID makes Archive a jsonapi.Object
func (a *Archive) ID() string { return a.Secret }

// Rev makes Archive a jsonapi.Object
func (a *Archive) Rev() string { return "" }

// DocType makes Archive a jsonapi.Object
func (a *Archive) DocType() string { return consts.Archives }

// Clone implements couchdb.Doc
func (a *Archive) Clone() couchdb.Doc {
	cloned := *a

	cloned.IDs = make([]string, len(a.IDs))
	copy(cloned.IDs, a.IDs)

	cloned.Files = make([]string, len(a.Files))
	copy(cloned.Files, a.Files)

	cloned.entries = make([]ArchiveEntry, len(a.entries))
	copy(cloned.entries, a.entries)
	return &cloned
}

// SetID makes Archive a jsonapi.Object
func (a *Archive) SetID(_ string) {}

// SetRev makes Archive a jsonapi.Object
func (a *Archive) SetRev(_ string) {}

func addPageToName(name string, page int) string {
	ext := filepath.Ext(name)
	basename := strings.TrimSuffix(name, ext)
	return fmt.Sprintf("%s (%d)%s", basename, page, ext)
}
