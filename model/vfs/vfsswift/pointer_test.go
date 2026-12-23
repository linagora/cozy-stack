package vfsswift_test

import (
	"context"
	"net/url"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/model/vfs/vfsswift"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/ncw/swift/v2/swifttest"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"
)

func TestCreateKeepsTheNewPointer(t *testing.T) {
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	db := &writeContentAtPrefixer{domain: "io.cozy.vfsswift.pointer.test", prefix: "io.cozy.vfsswift.pointer.test", context: "default"}
	swiftSrv, err := swifttest.NewSwiftServer("localhost")
	require.NoError(t, err)
	t.Cleanup(func() { swiftSrv.Close() })
	require.NoError(t, config.InitSwiftConnection(config.Fs{URL: &url.URL{
		Scheme:   "swift",
		Host:     "localhost",
		RawQuery: "UserName=swifttest&Password=swifttest&AuthURL=" + url.QueryEscape(swiftSrv.AuthURL),
	}}))
	sfs, err := vfsswift.NewV3(db, vfs.NewCouchdbIndexer(db), &writeContentAtDisk{}, config.Lock().ReadWrite(db, "vfs-swiftv3-pointer-test"))
	require.NoError(t, err)
	require.NoError(t, couchdb.ResetDB(db, consts.Files))
	t.Cleanup(func() { _ = couchdb.DeleteDB(db, consts.Files) })
	g, _ := errgroup.WithContext(context.Background())
	couchdb.DefineIndexes(g, db, couchdb.IndexesByDoctype(consts.Files))
	couchdb.DefineViews(g, db, couchdb.ViewsByDoctype(consts.Files))
	require.NoError(t, g.Wait())
	require.NoError(t, sfs.InitFs())

	doc, err := vfs.NewFileDoc("Plan.docs-note", consts.RootDirID, 0, nil, "application/vnd.twake.docs", "", time.Now(), false, false, false, nil)
	require.NoError(t, err)
	asOf := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	doc.SetNewPointer(vfs.Pointer{ExternalID: "doc-1", Role: "owner", AsOf: asOf})
	f, err := sfs.CreateFile(doc, nil)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	stored := &vfs.FileDoc{}
	require.NoError(t, couchdb.GetDoc(db, consts.Files, doc.ID(), stored))
	require.Equal(t, &vfs.Pointer{ExternalID: "doc-1", Role: "owner", AsOf: asOf}, stored.Pointer)
}
