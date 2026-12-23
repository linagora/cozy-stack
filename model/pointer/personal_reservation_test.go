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
	if id != "private-instance" || used || (document != "D" && document != "E") {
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
	client.Transport = indexTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Scheme != "http" || req.URL.Host != "127.0.0.1:5984" {
			return nil, fmt.Errorf("not fixture")
		}
		prefix := "/" + couchdb.EscapeCouchdbName(inst.DBPrefix()+"/"+consts.Files) + "/"
		if req.Method == http.MethodPut && strings.HasPrefix(req.URL.Path, prefix) && len(g.attempts) != 0 {
			// These are the actual process locks; the fixture runs no other writers.
			for _, mu := range []probe{
				&g.mu,
				cfg.Lock.ReadWrite(inst, "pointers").(probe),
				cfg.Lock.ReadWrite(inst, "vfs").(probe),
			} {
				if mu.TryLock() {
					mu.Unlock()
					return nil, fmt.Errorf("missing exclusion at publication")
				}
			}
			if putID != "" {
				return nil, fmt.Errorf("second Files PUT")
			}
			putID = strings.TrimPrefix(req.URL.Path, prefix)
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
	require.NoError(t, h.Handle(ctx, d))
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
	// A file-specific rule need not appear on the ancestor chain.
	seed(inst, consts.Permissions, "projected", obj{"permissions": obj{"files": obj{"type": consts.Files, "selector": "name", "values": []string{"Plan"}}}})
	before = snapshot()
	require.ErrorIs(t, h.Handle(ctx, command("E", "Plan")), errPersonalCreationUncoordinated)
	require.Equal(t, before, snapshot())
	checkDir(1)
}
