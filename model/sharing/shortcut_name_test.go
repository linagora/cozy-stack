package sharing

import (
	"os"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// shortcutNameFS records the names given to CreateFile, and fails the calls
// as scripted: createErrs[i] for the i-th CreateFile, closeErrs[i] for the
// Close of its upload. The names in taken exist in every directory.
type shortcutNameFS struct {
	vfs.VFS
	taken        map[string]bool
	createErrs   []error
	closeErrs    []error
	createdNames []string
}

func (fs *shortcutNameFS) DirChildExists(dirID, name string) (bool, error) {
	return fs.taken[name], nil
}

func (fs *shortcutNameFS) CreateFile(newdoc, olddoc *vfs.FileDoc, opts ...vfs.CreateOptions) (vfs.FileUpload, error) {
	call := len(fs.createdNames)
	fs.createdNames = append(fs.createdNames, newdoc.DocName)
	if err := errAt(fs.createErrs, call); err != nil {
		return nil, err
	}
	return &shortcutNameUpload{closeErr: errAt(fs.closeErrs, call)}, nil
}

func errAt(errs []error, i int) error {
	if i < len(errs) {
		return errs[i]
	}
	return nil
}

type shortcutNameUpload struct {
	vfs.FileUpload
	closeErr error
}

func (u *shortcutNameUpload) Write(p []byte) (int, error) { return len(p), nil }

func (u *shortcutNameUpload) Close() error { return u.closeErr }

func TestCreateShortcutFileRetries(t *testing.T) {
	body := []byte("[InternetShortcut]\nURL=https://example.net/\n")
	newDoc := func(t *testing.T) *vfs.FileDoc {
		t.Helper()
		doc, err := vfs.NewFileDoc("Drive.url", consts.RootDirID, int64(len(body)), nil,
			consts.ShortcutMimeType, "shortcut", time.Now(), false, false, false, nil)
		require.NoError(t, err)
		return doc
	}

	t.Run("OtherErrorIsNotRetried", func(t *testing.T) {
		fs := &shortcutNameFS{createErrs: []error{vfs.ErrFileTooBig}}
		doc := newDoc(t)

		err := createShortcutFile(fs, doc, body)
		assert.ErrorIs(t, err, vfs.ErrFileTooBig)
		assert.Equal(t, []string{"Drive.url"}, fs.createdNames)
		assert.Equal(t, "Drive.url", doc.DocName)
	})

	t.Run("TakenNameStopsAfterTheRetries", func(t *testing.T) {
		errs := make([]error, maxShortcutNameRetries+2)
		for i := range errs {
			errs[i] = os.ErrExist
		}
		fs := &shortcutNameFS{createErrs: errs}

		err := createShortcutFile(fs, newDoc(t), body)
		assert.ErrorIs(t, err, os.ErrExist)
		assert.Len(t, fs.createdNames, maxShortcutNameRetries+1)
	})

	t.Run("NameTakenAtCloseIsRetried", func(t *testing.T) {
		fs := &shortcutNameFS{
			taken:     map[string]bool{"Drive.url": true},
			closeErrs: []error{os.ErrExist},
		}
		doc := newDoc(t)

		require.NoError(t, createShortcutFile(fs, doc, body))
		assert.Equal(t, []string{"Drive.url", "Drive (2).url"}, fs.createdNames)
		assert.Equal(t, "Drive (2).url", doc.DocName)
	})
}
