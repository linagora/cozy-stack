package sharingactivity

import (
	"strings"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/capture"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/model/settings"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/utils"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConsumer(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	st := useRedis(t)

	t.Run("KeepsAWindowInOneDocument", func(t *testing.T) {
		inst := newInstance(t)
		root := mkdir(t, inst, nil, "Project")
		via := capture.Via{Type: capture.ViaSharing, ID: newDrive(t, inst, root).SID}
		file := capture.FileItem(mkfile(t, inst, root, "plan.txt"))
		for range 2 {
			capture.Record(inst, capture.Event{
				Action: capture.Downloaded, Item: file, Origin: capture.Origin{Actor: bob, Via: via},
			})
		}

		triggers := triggersOf(t, inst, WorkerFlush)
		require.Len(t, triggers, 1)
		infos := triggers[0].Infos()
		assert.Equal(t, "@in", infos.Type)
		assert.Equal(t, "5m2s", infos.Arguments)
		var msg FlushMessage
		require.NoError(t, infos.Message.Unmarshal(&msg))
		assert.Equal(t, Via{Type: via.Type, ID: via.ID}, msg.Via)

		require.NoError(t, flush(inst, &msg))
		require.NoError(t, flush(inst, &msg))
		docs := journal(t, inst)
		require.Len(t, docs, 1)
		require.Len(t, docs[0].Rows, 1)
		assert.Equal(t, 2, docs[0].Rows[0].Count)
	})

	t.Run("OpensAWindowAgainWhenItsFlushIsNotScheduled", func(t *testing.T) {
		inst := newInstance(t)
		via := Via{Type: capture.ViaLink, ID: "link"}
		record := func(inst *instance.Instance) {
			capture.Record(inst, capture.Event{
				Action: capture.Opened, Item: fileItem("file", "dir"),
				Origin: capture.Origin{Actor: bob, Via: capture.Via{Type: via.Type, ID: via.ID}},
			})
		}
		// CouchDB refuses a database name that starts with a digit.
		broken := *inst
		broken.Prefix = "0" + utils.RandomString(10)
		record(&broken)
		keys, err := st.c.Keys(st.ctx, "sharing-activity:"+viaKey(&broken, via)+"*").Result()
		require.NoError(t, err)
		assert.Empty(t, keys)

		record(inst)
		assert.Len(t, triggersOf(t, inst, WorkerFlush), 1)
	})

	t.Run("CountsNothing", func(t *testing.T) {
		link := capture.Via{Type: capture.ViaLink, ID: "link"}
		orgID := strings.ToLower("org" + utils.RandomString(10))
		org := newInstance(t, &lifecycle.Options{Domain: orgID + ".cozy.local", OrgID: orgID})
		withoutFlag := newInstance(t)
		withoutFlag.FeatureFlags = map[string]interface{}{FlagEnabled: false}
		for name, tc := range map[string]struct {
			inst   *instance.Instance
			action capture.Action
			origin capture.Origin
		}{
			"TheOwner":                 {newInstance(t), capture.Created, capture.Origin{Actor: capture.Actor{Owner: true}, Via: link}},
			"WithoutASharingOrLink":    {newInstance(t), capture.Created, capture.Origin{Actor: bob}},
			"AnActionWithoutASwitch":   {newInstance(t), capture.Trashed, capture.Origin{Actor: bob, Via: link}},
			"AnOrganizationInstance":   {org, capture.Created, capture.Origin{Actor: bob, Via: link}},
			"AnInstanceWithoutTheFlag": {withoutFlag, capture.Created, capture.Origin{Actor: bob, Via: link}},
		} {
			t.Run(name, func(t *testing.T) {
				capture.Record(tc.inst, capture.Event{Action: tc.action, Item: fileItem("file", "dir"), Origin: tc.origin})
				assert.Empty(t, triggersOf(t, tc.inst, WorkerFlush))
			})
		}
	})
}

func TestWriteActivity(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)

	t.Run("ASharedDrive", func(t *testing.T) {
		inst := newInstance(t)
		root := mkdir(t, inst, nil, "Project")
		sub := mkdir(t, inst, root, "Photos")
		gone := mkdir(t, inst, root, "Gone")
		require.NoError(t, inst.VFS().DeleteDirDoc(gone))
		setPreferences(t, inst, settings.NotificationFileCreated)
		via := Via{Type: capture.ViaSharing, ID: newDrive(t, inst, root).SID}
		over := newRow(eventOn(capture.Created, bob, fileItem("f3", sub.ID())))
		over.Item, over.Names = nil, nil
		overFolder := newRow(eventOn(capture.Created, bob, capture.DirItem(sub)))
		overFolder.Item = nil
		msg := &FlushMessage{Via: via, Window: "20261221T100000.000Z"}
		rows := func() []*Row {
			return []*Row{
				newRow(eventOn(capture.Opened, bob, fileItem("f1", sub.ID()))),
				newRow(eventOn(capture.Created, bob, fileItem("f1", sub.ID()))),
				newRow(eventOn(capture.Created, bob, capture.DirItem(sub))),
				newRow(eventOn(capture.Created, bob, fileItem("f2", gone.ID()))),
				overFolder,
				over,
			}
		}
		require.NoError(t, writeActivity(inst, msg, rows()))
		require.NoError(t, writeActivity(inst, msg, rows()))
		assert.Len(t, triggersOf(t, inst, WorkerPurge), 1)

		docs := journal(t, inst)
		require.Len(t, docs, 1)
		doc := docs[0]
		assert.Equal(t, "20261221T100000.000Z-sharing-"+via.ID, doc.ID())
		assert.Equal(t, via, doc.Via)
		assert.True(t, doc.WindowStart.Equal(time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)))
		assert.Equal(t, Item{ID: root.ID(), Type: consts.DirType, Name: "Project", DirID: consts.RootDirID}, doc.SharedItem)
		require.Len(t, doc.Rows, 3)
		assert.Equal(t, &Item{ID: sub.ID(), Type: consts.DirType, Name: "Photos", DirID: root.ID()}, doc.Rows[0].Item)
		assert.Equal(t, []string{"f1.txt"}, doc.Rows[0].Names)
		assert.Nil(t, doc.Rows[1].Item)
		assert.Equal(t, []string{"f2.txt"}, doc.Rows[1].Names)
		assert.Nil(t, doc.Rows[2].Item)
		for _, row := range doc.Rows {
			assert.Equal(t, consts.FileType, row.Target)
		}
	})

	t.Run("ALinkToAFile", func(t *testing.T) {
		inst := newInstance(t)
		dir := mkdir(t, inst, nil, "Folder")
		file := mkfile(t, inst, dir, "photo.txt")
		expired := time.Now().Add(-time.Minute)
		link := newLink(t, inst, &permission.Permission{ExpiresAt: &expired}, permission.Rule{Type: consts.Files, Values: []string{file.ID()}})
		row := newRow(eventOn(capture.Opened, capture.Actor{Anonymous: true}, capture.FileItem(file)))
		require.NoError(t, writeActivity(inst, &FlushMessage{Via: link, Window: formatWindow(time.Now())}, []*Row{row}))

		docs := journal(t, inst)
		require.Len(t, docs, 1)
		assert.Equal(t, newItem(capture.FileItem(file)), docs[0].SharedItem)
		assert.Equal(t, dir.ID(), docs[0].SharedItem.DirID)
	})

	t.Run("WritesNothing", func(t *testing.T) {
		inst := newInstance(t)
		root := mkdir(t, inst, nil, "Project")
		drive := newDrive(t, inst, root)
		synchronized := newDrive(t, inst, mkdir(t, inst, nil, "Synchronized"))
		synchronized.Drive = false
		require.NoError(t, couchdb.UpdateDoc(inst, synchronized))
		notOwned := newDrive(t, inst, mkdir(t, inst, nil, "Not owned"))
		notOwned.Owner = false
		require.NoError(t, couchdb.UpdateDoc(inst, notOwned))
		album := newLink(t, inst, &permission.Permission{}, permission.Rule{
			Type: consts.Files, Selector: couchdb.SelectorReferencedBy, Values: []string{"io.cozy.photos.albums/album"},
		})
		for name, tc := range map[string]struct {
			via    Via
			action capture.Action
		}{
			"ForASwitchTurnedOff":    {Via{capture.ViaSharing, drive.SID}, capture.Updated},
			"ForASynchronizedShare":  {Via{capture.ViaSharing, synchronized.SID}, capture.Opened},
			"ForADriveOfSomeoneElse": {Via{capture.ViaSharing, notOwned.SID}, capture.Opened},
			"ForASharingThatIsGone":  {Via{capture.ViaSharing, "gone"}, capture.Opened},
			"ForALinkThatIsGone":     {Via{capture.ViaLink, "gone"}, capture.Opened},
			"ForALinkWithoutOneRoot": {album, capture.Opened},
		} {
			t.Run(name, func(t *testing.T) {
				row := newRow(eventOn(tc.action, bob, fileItem("file", root.ID())))
				require.NoError(t, writeActivity(inst, &FlushMessage{Via: tc.via, Window: formatWindow(time.Now())}, []*Row{row}))
				assert.Empty(t, journal(t, inst))
			})
		}
	})
}

func newInstance(t *testing.T, opts ...*lifecycle.Options) *instance.Instance {
	t.Helper()
	if len(opts) == 0 {
		opts = []*lifecycle.Options{{Domain: "activity" + utils.RandomString(10) + ".cozy.local"}}
	}
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance(opts...)
	inst.FeatureFlags = map[string]interface{}{FlagEnabled: true}
	return inst
}

func setPreferences(t *testing.T, inst *instance.Instance, enabled ...string) {
	t.Helper()
	prefs := settings.DefaultNotificationPreferences()
	for event := range prefs.Mail.Events {
		prefs.Mail.Events[event] = false
	}
	for _, event := range enabled {
		prefs.Mail.Events[event] = true
	}
	require.NoError(t, couchdb.CreateNamedDocWithDB(inst, prefs))
}

func newDrive(t *testing.T, inst *instance.Instance, root *vfs.DirDoc) *sharing.Sharing {
	t.Helper()
	s, err := sharing.CreateDrive(inst, root.ID(), "", "")
	require.NoError(t, err)
	require.NoError(t, couchdb.CreateDoc(inst, s))
	return s
}

func newLink(t *testing.T, inst *instance.Instance, p *permission.Permission, rule permission.Rule) Via {
	t.Helper()
	p.Type = permission.TypeShareByLink
	p.Permissions = permission.Set{rule}
	require.NoError(t, couchdb.CreateDoc(inst, p))
	return Via{Type: capture.ViaLink, ID: p.ID()}
}

func mkdir(t *testing.T, inst *instance.Instance, parent *vfs.DirDoc, name string) *vfs.DirDoc {
	t.Helper()
	fs := inst.VFS()
	if parent == nil {
		var err error
		parent, err = fs.DirByID(consts.RootDirID)
		require.NoError(t, err)
	}
	dir, err := vfs.NewDirDocWithParent(name, parent, nil)
	require.NoError(t, err)
	require.NoError(t, fs.CreateDir(dir))
	return dir
}

func mkfile(t *testing.T, inst *instance.Instance, dir *vfs.DirDoc, name string) *vfs.FileDoc {
	t.Helper()
	doc, err := vfs.NewFileDoc(name, dir.ID(), 0, nil, "text/plain", "text", time.Now(), false, false, false, nil)
	require.NoError(t, err)
	f, err := inst.VFS().CreateFile(doc, nil)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	return doc
}

func journal(t *testing.T, inst *instance.Instance) []*Activity {
	t.Helper()
	var docs []*Activity
	err := couchdb.GetAllDocs(inst, consts.SharingsActivity, nil, &docs)
	if !couchdb.IsNoDatabaseError(err) {
		require.NoError(t, err)
	}
	return docs
}

func triggersOf(t *testing.T, inst *instance.Instance, worker string) []job.Trigger {
	t.Helper()
	triggers, err := job.System().GetAllTriggers(inst)
	require.NoError(t, err)
	var found []job.Trigger
	for _, trigger := range triggers {
		if trigger.Infos().WorkerType == worker {
			found = append(found, trigger)
		}
	}
	return found
}
