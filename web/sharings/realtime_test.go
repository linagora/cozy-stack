package sharings

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/realtime"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestForwardEventsStopsWhenClientIsGone(t *testing.T) {
	ds := &realtime.Subscriber{Channel: make(realtime.EventsChan, 1)}
	ch := make(chan *wsResponse)
	ctx, cancel := context.WithCancel(context.Background())

	ds.Channel <- &realtime.Event{
		Verb: realtime.EventUpdate,
		Doc:  &realtime.JSONDoc{Type: consts.Files, M: map[string]interface{}{"_id": "foo"}},
	}

	done := make(chan struct{})
	go func() {
		forwardEvents(ctx, ds, ch, func(e *realtime.Event) (*realtime.Event, bool) { return e, false })
		close(done)
	}()

	for len(ds.Channel) > 0 {
		time.Sleep(time.Millisecond)
	}
	cancel()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("forwardEvents kept running after the websocket writer stopped")
	}
}

func TestDriveRealtimePathsAreRelativeToTheRoot(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance()
	fs := inst.VFS()

	root, err := vfs.MkdirAll(fs, "/Private/Clients/Team")
	require.NoError(t, err)
	sub, err := vfs.Mkdir(fs, "/Private/Clients/Team/Meetings", nil)
	require.NoError(t, err)
	_, err = vfs.MkdirAll(fs, "/Private/Other")
	require.NoError(t, err)

	s := &sharing.Sharing{
		Drive: true,
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{root.ID()}}},
	}

	ds := &realtime.Subscriber{Channel: make(realtime.EventsChan, 1)}
	ch := make(chan *wsResponse)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go filterMapEvents(ctx, ds, ch, inst, s)

	send := func(e *realtime.Event) (*wsResponse, string) {
		t.Helper()
		ds.Channel <- e
		select {
		case res := <-ch:
			body, err := json.Marshal(res)
			require.NoError(t, err)
			assert.NotContains(t, string(body), "Private")
			assert.NotContains(t, string(body), "Clients")
			assert.NotContains(t, string(body), "Other")
			return res, string(body)
		case <-time.After(5 * time.Second):
			require.FailNow(t, "no event was forwarded")
			return nil, ""
		}
	}
	docPath := func(res *wsResponse, key string) interface{} {
		t.Helper()
		var m map[string]interface{}
		body, err := json.Marshal(res.Payload.Doc)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(body, &m))
		return m[key]
	}

	t.Run("DirDoc", func(t *testing.T) {
		res, _ := send(&realtime.Event{Verb: realtime.EventUpdate, Doc: sub.Clone().(*vfs.DirDoc)})
		assert.Equal(t, realtime.EventUpdate, res.Event)
		assert.Equal(t, "/Team/Meetings", docPath(res, "path"))
	})

	t.Run("TrashedFileDoc", func(t *testing.T) {
		file := &vfs.FileDoc{
			Type: consts.FileType, DocID: "trashed-file", DocName: "a.txt", DirID: consts.TrashDirID,
			Trashed: true, RestorePath: sub.Fullpath,
		}
		res, _ := send(&realtime.Event{Verb: realtime.EventUpdate, Doc: file})
		assert.Equal(t, "/Team/Meetings", docPath(res, "restore_path"))
	})

	t.Run("JSONDoc", func(t *testing.T) {
		doc := &realtime.JSONDoc{Type: consts.Files, M: map[string]interface{}{
			"_id": sub.ID(), "type": consts.DirType, "name": "Meetings", "path": sub.Fullpath,
		}}
		res, _ := send(&realtime.Event{Verb: realtime.EventUpdate, Doc: doc})
		assert.Equal(t, "/Team/Meetings", docPath(res, "path"))

		before := &realtime.JSONDoc{Type: consts.Files, Path: sub.Fullpath + "/a.txt", M: map[string]interface{}{
			"_id": "trashed-json", "type": consts.FileType, "name": "a.txt", "dir_id": sub.ID(),
		}}
		trashed := &realtime.JSONDoc{Type: consts.Files, M: map[string]interface{}{
			"_id": "trashed-json", "type": consts.FileType, "name": "a.txt", "dir_id": consts.TrashDirID,
			"trashed": true, "restore_path": sub.Fullpath,
		}}
		res, _ = send(&realtime.Event{Verb: realtime.EventUpdate, Doc: trashed, OldDoc: before})
		assert.Equal(t, realtime.EventUpdate, res.Event)
		assert.Equal(t, "/Team/Meetings", docPath(res, "restore_path"))

		typed := &vfs.FileDoc{
			Type: consts.FileType, DocID: "trashed-json", DocName: "a.txt", DirID: consts.TrashDirID,
			Trashed: true, RestorePath: sub.Fullpath,
		}
		typedRes, _ := send(&realtime.Event{Verb: realtime.EventUpdate, Doc: typed})
		assert.Equal(t, res.Event, typedRes.Event)
		assert.Equal(t, docPath(res, "restore_path"), docPath(typedRes, "restore_path"))
	})

	t.Run("MovedOutOfTheDrive", func(t *testing.T) {
		out := sub.Clone().(*vfs.DirDoc)
		out.Fullpath = "/Private/Other/Meetings"
		out.DirID = "private-other-id"
		res, _ := send(&realtime.Event{Verb: realtime.EventUpdate, Doc: out, OldDoc: sub})
		assert.Equal(t, realtime.EventDelete, res.Event)
		assert.Equal(t, sub.ID(), res.Payload.ID)
		assert.Nil(t, docPath(res, "path"))
		assert.Nil(t, docPath(res, "dir_id"))

		outJSON := &realtime.JSONDoc{Type: consts.Files, M: map[string]interface{}{
			"_id": sub.ID(), "type": consts.DirType, "name": "Meetings", "path": out.Fullpath, "dir_id": out.DirID,
		}}
		oldJSON := &realtime.JSONDoc{Type: consts.Files, M: map[string]interface{}{
			"_id": sub.ID(), "type": consts.DirType, "name": "Meetings", "path": sub.Fullpath, "dir_id": sub.DirID,
		}}
		res, _ = send(&realtime.Event{Verb: realtime.EventUpdate, Doc: outJSON, OldDoc: oldJSON})
		assert.Equal(t, realtime.EventDelete, res.Event)
		assert.Nil(t, docPath(res, "path"))
	})

	// As in _changes, a trashed folder leaves the drive.
	t.Run("TrashedFolder", func(t *testing.T) {
		trashed := sub.Clone().(*vfs.DirDoc)
		trashed.Fullpath = vfs.TrashDirName + "/Meetings"
		trashed.DirID = consts.TrashDirID
		trashed.RestorePath = root.Fullpath
		res, _ := send(&realtime.Event{Verb: realtime.EventUpdate, Doc: trashed, OldDoc: sub})
		assert.Equal(t, realtime.EventDelete, res.Event)
	})
}

func TestFileDriveRealtimeHidesTheRestorePath(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance()

	s := &sharing.Sharing{
		Drive:         true,
		DriveRootType: sharing.DriveRootTypeFile,
		Rules:         []sharing.Rule{{DocType: consts.Files, Values: []string{"root-file"}}},
	}
	ds := &realtime.Subscriber{Channel: make(realtime.EventsChan, 1)}
	ch := make(chan *wsResponse)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go filterMapEvents(ctx, ds, ch, inst, s)

	file := &vfs.FileDoc{
		Type: consts.FileType, DocID: "root-file", DocName: "a.txt", DirID: consts.TrashDirID,
		Trashed: true, RestorePath: "/Private/Clients",
	}
	ds.Channel <- &realtime.Event{Verb: realtime.EventUpdate, Doc: file}
	select {
	case res := <-ch:
		body, err := json.Marshal(res)
		require.NoError(t, err)
		assert.NotContains(t, string(body), "Private")
	case <-time.After(5 * time.Second):
		require.FailNow(t, "no event was forwarded")
	}
}

// driveWatcher is a member that watches a drive. Its writer is blocked between
// the calls to drain.
type driveWatcher struct {
	ch   chan *wsResponse
	done chan struct{} // closed with the socket
}

func watchDrive(t *testing.T, inst *instance.Instance, rootID string, redis bool) *driveWatcher {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	ds := realtime.GetHub().Subscriber(inst)
	t.Cleanup(func() {
		cancel()
		ds.Close()
	})
	ds.Subscribe(consts.Files)
	events := ds
	if redis {
		events = &realtime.Subscriber{Channel: make(realtime.EventsChan, 100)}
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case e := <-ds.Channel:
					events.Channel <- &realtime.Event{Verb: e.Verb, Doc: asRedisDoc(e.Doc), OldDoc: asRedisDoc(e.OldDoc)}
				}
			}
		}()
	}
	s := &sharing.Sharing{
		Drive: true,
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{rootID}}},
	}
	w := &driveWatcher{ch: make(chan *wsResponse), done: make(chan struct{})}
	go func() {
		defer close(w.done)
		filterMapEvents(ctx, events, w.ch, inst, s)
	}()
	return w
}

// asRedisDoc keeps what the redis hub sends of a document.
func asRedisDoc(doc realtime.Doc) realtime.Doc {
	if doc == nil {
		return nil
	}
	m := map[string]interface{}{}
	if buf, err := json.Marshal(doc); err == nil {
		_ = json.Unmarshal(buf, &m)
	}
	j := &realtime.JSONDoc{Type: doc.DocType(), M: m}
	if f, ok := doc.(*vfs.FileDoc); ok {
		j.Path = f.EventPath()
	}
	return j
}

// drain gives the verbs received for each document, with the path if any.
func (w *driveWatcher) drain(t *testing.T) map[string][]string {
	t.Helper()
	received := map[string][]string{}
	for {
		select {
		case res := <-w.ch:
			body, err := json.Marshal(res)
			require.NoError(t, err)
			assert.NotContains(t, string(body), "Private")
			var msg struct {
				Payload struct {
					Doc struct {
						Path string `json:"path"`
					} `json:"doc"`
				} `json:"payload"`
			}
			require.NoError(t, json.Unmarshal(body, &msg))
			got := strings.TrimSpace(res.Event + " " + msg.Payload.Doc.Path)
			received[res.Payload.ID] = append(received[res.Payload.ID], got)
		case <-time.After(time.Second):
			return received
		}
	}
}

func (w *driveWatcher) closed() bool {
	select {
	case <-w.done:
		return true
	default:
		return false
	}
}

// The owner can make several changes before the events of a member are sent:
// each event is for the place of the document in its own revision, and they
// come in any order.
func TestDriveRealtimeQueuedMoves(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance()
	fs := inst.VFS()

	mkdir := func(t *testing.T, name string) *vfs.DirDoc {
		t.Helper()
		dir, err := vfs.MkdirAll(fs, name)
		require.NoError(t, err)
		return dir
	}
	mkfile := func(t *testing.T, dir *vfs.DirDoc, name string) *vfs.FileDoc {
		t.Helper()
		doc, err := vfs.NewFileDoc(name, dir.ID(), -1, nil, "text/plain", "text", time.Now(), false, false, false, nil)
		require.NoError(t, err)
		f, err := fs.CreateFile(doc, nil)
		require.NoError(t, err)
		require.NoError(t, f.Close())
		return doc
	}
	tag := func(t *testing.T, id string) {
		t.Helper()
		doc, err := fs.FileByID(id)
		require.NoError(t, err)
		_, err = vfs.ModifyFileMetadata(fs, doc, &vfs.DocPatch{Tags: &[]string{"reviewed"}})
		require.NoError(t, err)
	}
	patchDir := func(t *testing.T, id string, patch *vfs.DocPatch) {
		t.Helper()
		dir, err := fs.DirByID(id)
		require.NoError(t, err)
		_, err = vfs.ModifyDirMetadata(fs, dir, patch)
		require.NoError(t, err)
	}

	for name, redis := range map[string]bool{"Memory": false, "Redis": true} {
		t.Run(name, func(t *testing.T) {
			private := mkdir(t, "/Private"+name)
			root := mkdir(t, private.Fullpath+"/Team")
			privateID, rootID := private.ID(), root.ID()

			out := mkdir(t, root.Fullpath+"/Out")
			outInner := mkdir(t, root.Fullpath+"/Out/Inner")
			secret := mkfile(t, out, "secret.txt")
			in := mkdir(t, private.Fullpath+"/In")
			draft := mkfile(t, in, "draft.txt")
			report := mkfile(t, root, "report.txt")
			old := mkdir(t, root.Fullpath+"/Old")
			oldInner := mkdir(t, root.Fullpath+"/Old/Inner")
			notes := mkfile(t, oldInner, "notes.txt")
			salaries := mkdir(t, private.Fullpath+"/Salaries")
			deep := mkdir(t, root.Fullpath+"/Meetings/Deep")
			agenda := mkfile(t, deep, "agenda.txt")

			w := watchDrive(t, inst, rootID, redis)
			w.drain(t) // what is left of the creations
			block := func(t *testing.T) {
				t.Helper()
				mkdir(t, root.Fullpath+"/Blocker "+t.Name()[strings.LastIndex(t.Name(), "/")+1:])
			}

			t.Run("FolderLeavesTheDrive", func(t *testing.T) {
				block(t)
				patchDir(t, out.ID(), &vfs.DocPatch{DirID: &privateID})
				tag(t, secret.ID())
				received := w.drain(t)
				assert.Equal(t, []string{"DELETED"}, received[out.ID()])
				assert.Empty(t, received[outInner.ID()])
				assert.Empty(t, received[secret.ID()])
			})

			t.Run("FolderEntersTheDrive", func(t *testing.T) {
				block(t)
				tag(t, draft.ID()) // still private
				patchDir(t, in.ID(), &vfs.DocPatch{DirID: &rootID})
				received := w.drain(t)
				assert.Equal(t, []string{"UPDATED /Team/In"}, received[in.ID()])
				assert.Empty(t, received[draft.ID()])
			})

			t.Run("FileChangesFolder", func(t *testing.T) {
				block(t)
				tag(t, report.ID())
				doc, err := fs.FileByID(report.ID())
				require.NoError(t, err)
				_, err = vfs.ModifyFileMetadata(fs, doc, &vfs.DocPatch{DirID: &privateID})
				require.NoError(t, err)
				tag(t, report.ID())
				assert.ElementsMatch(t, []string{"UPDATED", "DELETED"}, w.drain(t)[report.ID()])
			})

			t.Run("TrashedFolder", func(t *testing.T) {
				block(t)
				doc, err := fs.DirByID(old.ID())
				require.NoError(t, err)
				_, err = vfs.TrashDir(fs, doc)
				require.NoError(t, err)
				received := w.drain(t)
				for _, id := range []string{old.ID(), oldInner.ID(), notes.ID()} {
					assert.Equal(t, []string{"DELETED"}, received[id])
				}
			})

			// A notification has the content that its sender wants
			t.Run("Notification", func(t *testing.T) {
				notified := &couchdb.JSONDoc{Type: consts.Files, M: map[string]interface{}{
					"_id": rootID, "type": consts.DirType, "name": "Team", "path": private.Fullpath,
				}}
				realtime.GetHub().Publish(inst, realtime.EventNotify, notified, nil)
				forged := &couchdb.JSONDoc{Type: consts.Files, M: map[string]interface{}{
					"_id": salaries.ID(), "type": consts.DirType, "path": root.Fullpath + "/Forged",
				}}
				realtime.GetHub().Publish(inst, realtime.EventNotify, forged, nil)
				received := w.drain(t)
				assert.Equal(t, []string{"NOTIFIED /Team"}, received[rootID])
				assert.Empty(t, received[salaries.ID()])
				patchDir(t, salaries.ID(), &vfs.DocPatch{Tags: &[]string{"secret"}})
				patchDir(t, deep.ID(), &vfs.DocPatch{Tags: &[]string{"shared"}})
				received = w.drain(t)
				assert.Empty(t, received[salaries.ID()])
				assert.Equal(t, []string{"UPDATED /Team/Meetings/Deep"}, received[deep.ID()])
				assert.False(t, w.closed())
			})

			// The socket is closed when the root moves: the client reconnects
			t.Run("RootRenamed", func(t *testing.T) {
				block(t)
				for _, name := range []string{"Spring", "Summer"} {
					patchDir(t, rootID, &vfs.DocPatch{Name: &name})
					tag(t, agenda.ID())
				}
				received := w.drain(t)
				require.Len(t, received[rootID], 1)
				assert.Contains(t, []string{"UPDATED /Spring", "UPDATED /Summer"}, received[rootID][0])
				for id, events := range received {
					assert.NotContains(t, events, "DELETED", id)
				}
				assert.True(t, w.closed())

				w = watchDrive(t, inst, rootID, redis)
				created := mkdir(t, private.Fullpath+"/Summer/New")
				assert.Equal(t, []string{"CREATED /Summer/New"}, w.drain(t)[created.ID()])
			})

			t.Run("AncestorRenamed", func(t *testing.T) {
				w := watchDrive(t, inst, rootID, redis)
				renamed := "PrivateRenamed" + name
				patchDir(t, privateID, &vfs.DocPatch{Name: &renamed})
				received := w.drain(t)
				assert.Equal(t, []string{"UPDATED /Summer"}, received[rootID])
				for id, events := range received {
					assert.NotContains(t, events, "DELETED", id)
				}
				assert.True(t, w.closed())
			})
		})
	}
}

// The events are published from goroutines: a folder can come before its parent
func TestDriveRealtimeWhileTheRootMoves(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance()
	fs := inst.VFS()

	root, err := vfs.MkdirAll(fs, "/Private/Team")
	require.NoError(t, err)
	draft, err := vfs.MkdirAll(fs, "/Private/Team/Meetings/Draft")
	require.NoError(t, err)
	meetings, err := fs.DirByPath("/Private/Team/Meetings")
	require.NoError(t, err)

	s := &sharing.Sharing{
		Drive: true,
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{root.ID()}}},
	}
	ds := &realtime.Subscriber{Channel: make(realtime.EventsChan, 3)}
	w := &driveWatcher{ch: make(chan *wsResponse), done: make(chan struct{})}
	// A watcher left running would block the realtime tests that come after
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		defer close(w.done)
		filterMapEvents(ctx, ds, w.ch, inst, s)
	}()
	for _, doc := range []*vfs.DirDoc{draft, meetings, root} {
		moved := doc.Clone().(*vfs.DirDoc)
		moved.Fullpath = strings.Replace(doc.Fullpath, "/Private/Team", "/Private/Renamed", 1)
		ds.Channel <- &realtime.Event{Verb: realtime.EventUpdate, Doc: moved, OldDoc: doc}
	}
	received := w.drain(t)
	assert.Equal(t, map[string][]string{root.ID(): {"UPDATED /Team"}}, received)
	assert.True(t, w.closed())
}
