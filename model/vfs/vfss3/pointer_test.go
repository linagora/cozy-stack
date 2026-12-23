package vfss3_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/model/vfs/vfss3"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/lock"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"
)

type pointerTestDB struct{}

func (pointerTestDB) DBCluster() int         { return 0 }
func (pointerTestDB) DomainName() string     { return "io.cozy.vfss3.pointer.test" }
func (pointerTestDB) DBPrefix() string       { return "io.cozy.vfss3.pointer.test" }
func (pointerTestDB) GetContextName() string { return "default" }

func TestCreateKeepsTheNewPointerOnly(t *testing.T) {
	if testing.Short() {
		t.Skip("CouchDB and Docker are required for this test")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	mf := testutils.StartMinio(t)
	require.NoError(t, config.InitS3Connection(config.Fs{
		URL: mf.FsURL(),
		S3:  config.FsS3{Buckets: map[string]config.FsS3Bucket{"default": {Name: "pointer-test"}}},
	}))
	db := pointerTestDB{}
	for _, doctype := range []string{consts.Files, consts.FilesVersions} {
		require.NoError(t, couchdb.ResetDB(db, doctype))
		t.Cleanup(func() { _ = couchdb.DeleteDB(db, doctype) })
	}
	g := new(errgroup.Group)
	couchdb.DefineIndexes(g, db, couchdb.IndexesByDoctype(consts.Files))
	couchdb.DefineViews(g, db, couchdb.ViewsByDoctype(consts.Files))
	require.NoError(t, g.Wait())
	fs, err := vfss3.New(db, vfs.NewCouchdbIndexer(db), writeContentAtDisk{}, lock.NewInMemory().ReadWrite(db, "vfs"))
	require.NoError(t, err)
	require.NoError(t, fs.InitFs())

	create := func(doc *vfs.FileDoc) *vfs.FileDoc {
		t.Helper()
		f, err := fs.CreateFile(doc, nil)
		require.NoError(t, err)
		require.NoError(t, f.Close())
		stored := &vfs.FileDoc{}
		require.NoError(t, couchdb.GetDoc(db, consts.Files, doc.ID(), stored))
		return stored
	}
	newDoc := func(name string) *vfs.FileDoc {
		doc, err := vfs.NewFileDoc(name, consts.RootDirID, 0, nil, "application/vnd.twake.docs", "", time.Now(), false, false, false, nil)
		require.NoError(t, err)
		return doc
	}

	asOf := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	doc := newDoc("Plan.docs-note")
	doc.SetNewPointer(vfs.Pointer{ExternalID: "doc-1", Role: "owner", AsOf: asOf})
	stored := create(doc)
	require.Equal(t, &vfs.Pointer{ExternalID: "doc-1", Role: "owner", AsOf: asOf}, stored.Pointer)
	require.Zero(t, stored.ByteSize)

	// The next update writes the identity it is given, or takes it away.
	stored.SetNewPointer(vfs.Pointer{ExternalID: "doc-1", Role: "reader", AsOf: asOf.Add(time.Minute)})
	renamed, err := vfs.ModifyFileMetadata(fs, stored, &vfs.DocPatch{Name: ptr("Budget.docs-note")})
	require.NoError(t, err)
	require.Equal(t, "reader", renamed.Pointer.Role)
	renamed.SetNewPointer(vfs.Pointer{})
	detached, err := vfs.ModifyFileMetadata(fs, renamed, &vfs.DocPatch{})
	require.NoError(t, err)
	require.Nil(t, detached.Pointer)

	// The identity of a request body or of a clone is not the stack's.
	var forged vfs.FileDoc
	require.NoError(t, json.Unmarshal([]byte(`{"pointer":{"externalId":"doc-2"}}`), &forged))
	sent := newDoc("Forged.docs-note")
	sent.Pointer = forged.Pointer
	require.Nil(t, create(sent).Pointer)
	source := newDoc("Copy.docs-note")
	source.SetNewPointer(vfs.Pointer{ExternalID: "doc-3"})
	cloned := source.Clone().(*vfs.FileDoc)
	cloned.MD5Sum = nil // the clone of a nil checksum is an empty one
	require.Nil(t, create(cloned).Pointer)
}

func ptr[T any](v T) *T { return &v }
