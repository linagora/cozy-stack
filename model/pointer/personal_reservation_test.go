//go:build isolated_pointer

package pointer

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/couchdb/revision"
	"github.com/cozy/cozy-stack/pkg/lock"
	"github.com/cozy/cozy-stack/pkg/prefixer"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/stretchr/testify/require"
)

// Only this test process and a fresh CouchDB share the network namespace.
// The only application writer owns a private temporary directory and creates
// the databases from scratch. No other clients, jobs or consumers run.
type isolatedInventory struct {
	mu       sync.Mutex
	attempts map[string]struct{}
}

func (g *isolatedInventory) reserve(id, document string) (func(), error) {
	g.mu.Lock()
	_, used := g.attempts[document]
	if id != "private-instance" || used || len(document) != 1 || !strings.Contains("DEFGHI", document) {
		g.mu.Unlock()
		return nil, errPersonalCreationUncoordinated
	}
	g.attempts[document] = struct{}{}
	return g.mu.Unlock, nil
}

func TestReservedPersonalDelivery(t *testing.T) {
	require.Equal(t, "fresh-loopback-only", os.Getenv("ISOLATED_POINTER_FIXTURE"))
	config.UseTestFile(t)
	cfg := config.GetConfig()
	cfg.Lock = lock.NewInMemory()
	cfg.Realtime = nil
	storage := t.TempDir()
	cfg.Fs.URL = &url.URL{Scheme: "file", Host: "localhost", Path: storage}
	inst := &instance.Instance{Domain: "private.example.test"}
	const marks = "io.cozy.files.pointer.syncs"
	const folder = "bound-directory"
	g := &isolatedInventory{attempts: make(map[string]struct{})}
	client := config.CouchClient()
	direct := &http.Transport{DisableKeepAlives: true}
	defer direct.CloseIdleConnections()
	type probe interface {
		TryLock() bool
		Unlock()
	}
	var putID string
	var inspecting bool
	var afterLockedRead func() error
	var filesPUTs int
	permissionsPage := "/" + couchdb.EscapeCouchdbName(inst.DBPrefix()+"/"+consts.Permissions) + "/_all_docs"
	guardedPages := map[string]bool{}
	trigger := permissionsPage
	client.Transport = indexTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Scheme != "http" || req.URL.Host != "127.0.0.1:5984" {
			return nil, fmt.Errorf("not fixture")
		}
		if req.Method == http.MethodPut && strings.HasPrefix(req.URL.Path, "/"+couchdb.EscapeCouchdbName(inst.DBPrefix()+"/"+consts.Files)+"/") {
			filesPUTs++
		}
		if req.URL.Path == trigger && afterLockedRead != nil {
			mu := cfg.Lock.ReadWrite(inst, "vfs").(probe)
			if mu.TryLock() {
				mu.Unlock()
			} else {
				// Interleave a visibility change after CouchDB answered the chosen read.
				res, err := direct.RoundTrip(req)
				if err != nil {
					return nil, err
				}
				hook := afterLockedRead
				afterLockedRead = nil
				if err := hook(); err != nil {
					res.Body.Close()
					return nil, err
				}
				return res, nil
			}
		}
		if inspecting {
			// The fixture has no competing writers. Probe the actual locks before
			// forwarding requests, including the first inventory and visibility reads.
			prefix := func(dt string) string { return "/" + couchdb.EscapeCouchdbName(inst.DBPrefix()+"/"+dt) + "/" }
			locks := []probe{&g.mu}
			if !strings.HasSuffix(req.URL.Path, "/private-instance") {
				locks = append(locks, cfg.Lock.ReadWrite(inst, "pointers").(probe))
			}
			for _, dt := range []string{consts.Files, consts.Sharings, consts.Permissions} {
				if req.URL.Path == prefix(dt)+"_all_docs" {
					guardedPages[dt] = true
				}
			}
			if req.Method == http.MethodPut && strings.HasPrefix(req.URL.Path, prefix(consts.Files)) {
				if putID != "" || len(guardedPages) != 3 {
					return nil, fmt.Errorf("unexpected Files PUT")
				}
				putID = strings.TrimPrefix(req.URL.Path, prefix(consts.Files))
				locks = append(locks, cfg.Lock.ReadWrite(inst, "vfs").(probe))
			}
			for _, mu := range locks {
				if mu.TryLock() {
					mu.Unlock()
					return nil, fmt.Errorf("missing exclusion during %s", req.URL.Path)
				}
			}
		}
		return direct.RoundTrip(req)
	})
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	require.NoError(t, couchdb.CreateDB(prefixer.GlobalPrefixer, consts.Instances))
	dts := []string{consts.Files, consts.Sharings, consts.Permissions, consts.PointerFolders, consts.Apps, marks}
	for _, dt := range dts {
		require.NoError(t, couchdb.CreateDB(inst, dt))
	}
	for _, view := range []*couchdb.View{couchdb.FilesByParentView, couchdb.SharingsByDocTypeView, couchdb.PermissionsShareByCView} {
		require.NoError(t, couchdb.DefineView(inst, view))
	}
	type obj = map[string]any
	seed := func(db prefixer.Prefixer, dt, id string, fields obj) {
		t.Helper()
		fields["_id"] = id
		require.NoError(t, couchdb.CreateNamedDoc(db, &couchdb.JSONDoc{Type: dt, M: fields}))
	}
	seed(prefixer.GlobalPrefixer, consts.Instances, "private-instance", obj{"domain": inst.Domain, "context": "first", "org_id": "org"})
	seed(inst, consts.Files, consts.RootDirID, obj{"type": "directory", "path": "/"})
	seed(inst, consts.Files, folder, obj{"type": "directory", "dir_id": consts.RootDirID, "name": "Docs", "path": "/Docs"})
	seed(inst, consts.PointerFolders, "docs", obj{"directory_id": folder})
	seed(inst, consts.Apps, consts.Apps+"/docs", obj{"slug": "docs", "state": "ready", "magic_folder": "Docs", "intents": []obj{{"action": "OPEN", "type": []string{docsMIME}, "href": "/"}}})
	now := time.Now().UTC().Truncate(time.Second)
	seed(inst, marks, "personal-"+strings.ReplaceAll(docsMIME, "/", "_"), obj{"asOf": now.Add(-time.Minute)})
	dir := filepath.Join(storage, inst.DirName(), "Docs")
	require.NoError(t, os.MkdirAll(dir, 0700))
	snapshot := func() map[string]string {
		t.Helper()
		seq := map[string]string{}
		for _, dt := range dts {
			st, err := couchdb.DBStatus(inst, dt)
			require.NoError(t, err)
			require.True(t, st.SingleReplica)
			require.NotEmpty(t, st.UpdateSeq)
			seq[dt] = st.UpdateSeq
		}
		return seq
	}
	checkDir := func(n int) {
		t.Helper()
		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		require.Len(t, entries, n)
	}
	policy := config.PersonalEnsure{Enabled: true, ExclusiveDocsIngress: true, Organization: "org", InstanceID: "private-instance", Domain: inst.Domain}
	h := docsDelivery{policy: policy, contextName: "first"}
	command := func(doc, name string) amqp.Delivery {
		return amqp.Delivery{Exchange: rabbitmq.ExchangeDrive, RoutingKey: RoutingKeyBatch, Body: []byte(fmt.Sprintf(`{"app":"docs-side-service","mime":"application/vnd.twake.docs","folder":"Docs","items":[{"instance":"private.example.test","op":"ensure","externalId":%q,"name":%q,"role":"owner","trashed":false,"asOf":%q}]}`, doc, name, now.Format(time.RFC3339)))}
	}
	ctx := context.Background()
	d := command("D", "Budget")
	before := snapshot()
	require.ErrorIs(t, h.Handle(ctx, d), errPersonalCreationUncoordinated)
	h.guard = g
	h.policy.Enabled = false
	require.ErrorIs(t, h.Handle(ctx, d), errPersonalEnsureUnavailable)
	h.policy.Enabled = true
	d.Redelivered = true
	require.ErrorIs(t, h.Handle(ctx, d), errPersonalCreationUncoordinated)
	require.Equal(t, before, snapshot())
	checkDir(0)
	d.Redelivered = false
	inspecting = true
	require.NoError(t, h.Handle(ctx, d))
	inspecting = false
	state, id, err := inspectPersonalDocument(inst, docsMIME, "D")
	require.NoError(t, err)
	require.Equal(t, personalDocumentExisting, state)
	require.NotEmpty(t, id)
	require.Equal(t, putID, id)
	t.Logf("first Files PUT %s while holding reservation, pointers and vfs", id)
	var file vfs.FileDoc
	require.NoError(t, couchdb.GetDoc(inst, consts.Files, id, &file))
	require.Equal(t, 1, revision.Generation(file.Rev()))
	require.Equal(t, folder, file.DirID)
	require.Equal(t, "Budget", file.Name())
	require.Equal(t, docsMIME, file.Mime)
	require.Equal(t, &vfs.Pointer{ExternalID: "D", Role: "owner", AsOf: now}, file.Pointer)
	require.Equal(t, "docs", file.CozyMetadata.CreatedByApp)
	require.Equal(t, "https://private.example.test/", file.CozyMetadata.CreatedOn)
	info, err := os.Lstat(filepath.Join(dir, "Budget"))
	require.NoError(t, err)
	require.True(t, info.Mode().IsRegular())
	require.Zero(t, info.Size())
	checkDir(1)
	after := snapshot()
	require.NotEqual(t, before[consts.Files], after[consts.Files])
	before[consts.Files] = after[consts.Files]
	require.Equal(t, before, after)
	require.ErrorIs(t, h.Handle(ctx, d), errPersonalCreationUncoordinated)
	require.Equal(t, after, snapshot())
	// Another document cannot take the occupied title. Preserve the refusal
	// category without including a physical path in the handler error.
	err = h.Handle(ctx, command("F", "Budget"))
	require.ErrorIs(t, err, errPersonalEnsureApplication)
	require.ErrorContains(t, err, "personal pointer not created")
	require.NotContains(t, err.Error(), storage)
	require.Equal(t, after, snapshot())
	checkDir(1)
	// A failed final read cannot leave even an unpublished physical object.
	published := filesPUTs
	afterLockedRead = func() error { return fmt.Errorf("interrupted final page") }
	require.ErrorIs(t, h.Handle(ctx, command("G", "Draft")), errPersonalEnsureApplication)
	require.Nil(t, afterLockedRead)
	require.Equal(t, published, filesPUTs)
	require.Equal(t, after, snapshot())
	checkDir(1)
	// A link on the root can appear after the initial ancestry check.
	rootLink := &permission.Permission{
		Type: permission.TypeShareByLink, SourceID: consts.Apps + "/docs",
		Codes:       map[string]string{"email": "fixture-root"},
		Permissions: permission.Set{{Type: consts.Files, Values: []string{consts.RootDirID}, Verbs: permission.ALL}},
	}
	// DirChildExists is the last collision check before the privacy check.
	view := couchdb.FilesByParentView.Name
	trigger = "/" + couchdb.EscapeCouchdbName(inst.DBPrefix()+"/"+consts.Files) + "/_design/" + view + "/_view/" + view
	afterLockedRead = func() error { return couchdb.CreateDoc(inst, rootLink) }
	require.ErrorIs(t, h.Handle(ctx, command("I", "Memo")), errPersonalEnsureApplication)
	require.Nil(t, afterLockedRead)
	require.Equal(t, published, filesPUTs)
	parent, err := privateFolder(inst, folder)
	require.NoError(t, err)
	require.Nil(t, parent)
	checkDir(1)
	require.NoError(t, couchdb.DeleteDoc(inst, rootLink))
	after[consts.Permissions] = snapshot()[consts.Permissions]
	require.Equal(t, after, snapshot())
	// A file-specific rule need not appear on the ancestor chain.
	link := &permission.Permission{
		Type: permission.TypeShareByLink, SourceID: consts.Apps + "/docs",
		Codes:       map[string]string{"email": "fixture-plan"},
		Permissions: permission.Set{{Type: consts.Files, Selector: "name", Values: []string{"Plan"}, Verbs: permission.ALL}},
	}
	// The link does not match the ancestry and was not in the page already
	// read. Only revalidating its sequence detects the changed inventory.
	trigger = permissionsPage
	afterLockedRead = func() error { return couchdb.CreateDoc(inst, link) }
	require.ErrorIs(t, h.Handle(ctx, command("H", "Plan")), errPersonalEnsureApplication)
	require.Nil(t, afterLockedRead)
	require.Equal(t, published, filesPUTs)
	withLink := snapshot()
	require.NotEqual(t, after[consts.Permissions], withLink[consts.Permissions])
	after[consts.Permissions] = withLink[consts.Permissions]
	require.Equal(t, after, withLink)
	checkDir(1)
	active, err := permission.GetForShareCode(inst, "fixture-plan")
	require.NoError(t, err)
	require.NoError(t, inst.MakeVFS())
	parent, err = privateFolder(inst, folder)
	require.NoError(t, err)
	require.NotNil(t, parent)
	require.Error(t, vfs.Allows(inst.VFS(), active.Permissions, permission.GET, parent))
	projected, err := vfs.NewFileDoc("Plan", folder, 0, nil, docsMIME, "text", now, false, false, false, nil)
	require.NoError(t, err)
	require.NoError(t, vfs.Allows(inst.VFS(), active.Permissions, permission.GET, projected))
	before = snapshot()
	require.ErrorIs(t, h.Handle(ctx, command("E", "Plan")), errPersonalCreationUncoordinated)
	require.Equal(t, published, filesPUTs)
	require.Equal(t, before, snapshot())
	checkDir(1)
}
