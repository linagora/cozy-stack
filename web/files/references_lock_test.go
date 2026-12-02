package files

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/lock"
	"github.com/cozy/cozy-stack/pkg/prefixer"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A listing must not read-lock the VFS again while it holds it: with the
// in-memory lock, a writer waiting in between deadlocks the instance.
func TestListReferencesDoesNotNestTheVFSLock(t *testing.T) {
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	conf := config.GetConfig()
	readers := &vfsReaders{Getter: conf.Lock}
	conf.Lock = readers
	t.Cleanup(func() { conf.Lock = readers.Getter })

	setup := testutils.NewSetup(t, t.Name())
	fs := setup.GetTestInstance().VFS()
	dir, err := vfs.NewDirDoc(fs, "album-dir", consts.RootDirID, nil)
	require.NoError(t, err)
	require.NoError(t, fs.CreateDir(dir))
	sub, err := vfs.NewDirDoc(fs, "sub", dir.ID(), nil)
	require.NoError(t, err)
	require.NoError(t, fs.CreateDir(sub))
	doc, err := vfs.NewFileDoc("photo.txt", sub.ID(), -1, nil, "text/plain", "text", time.Now(), false, false, false, nil)
	require.NoError(t, err)
	doc.ReferencedBy = []couchdb.DocReference{{Type: "io.cozy.photos.albums", ID: "album"}}
	f, err := fs.CreateFile(doc, nil)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	// A files permission on a parent folder makes AllowVFS read the file path
	_, token := setup.GetTestClient("io.cozy.photos.albums:GET " + consts.Files + ":GET:" + dir.ID())
	ts := setup.GetTestServerMultipleRoutes(map[string]func(*echo.Group){
		"/data": func(g *echo.Group) { ReferencesRoutes(g.Group("/:doctype")) },
	})
	readers.max.Store(0)
	testutils.CreateTestClient(t, ts.URL).
		GET("/data/io.cozy.photos.albums/album/relationships/references").
		WithQuery("include", "files").
		WithHeader("Authorization", "Bearer "+token).
		Expect().Status(200)
	assert.EqualValues(t, 1, readers.max.Load(), "the most readers of the vfs lock at once")
}

// vfsReaders records the most readers of the "vfs" locks at once.
type vfsReaders struct {
	lock.Getter
	n, max atomic.Int32
}

func (r *vfsReaders) ReadWrite(db prefixer.Prefixer, name string) lock.ErrorRWLocker {
	if name != "vfs" {
		return r.Getter.ReadWrite(db, name)
	}
	return &countedLock{ErrorRWLocker: r.Getter.ReadWrite(db, name), r: r}
}

type countedLock struct {
	lock.ErrorRWLocker
	r *vfsReaders
}

func (c *countedLock) RLock() error {
	err := c.ErrorRWLocker.RLock()
	n := c.r.n.Add(1)
	for m := c.r.max.Load(); n > m && !c.r.max.CompareAndSwap(m, n); m = c.r.max.Load() {
	}
	return err
}

func (c *countedLock) RUnlock() {
	c.r.n.Add(-1)
	c.ErrorRWLocker.RUnlock()
}
