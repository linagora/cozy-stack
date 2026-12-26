package pointer

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/capture"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/stretchr/testify/require"
)

// withDocsSender declares the side service of the Docs pointers, whose mime
// types the folder moves look for.
func withDocsSender(t *testing.T) {
	t.Helper()
	conf := config.GetConfig()
	senders := conf.PointerSenders
	conf.PointerSenders = []config.PointerSender{{User: "twake-docs", App: "docs-side-service", Mimes: []string{docsMime}}}
	t.Cleanup(func() { conf.PointerSenders = senders })
}

// runFolderMoves runs the folder jobs pushed since the last run, then the
// event jobs they pushed, and returns the events of the gesture made at at by
// file, once per event ID: the broker of the test stack runs the jobs too.
func runFolderMoves(t *testing.T, inst *instance.Instance, done map[string]bool, at time.Time) map[string][]rabbitmq.CloudEvent {
	t.Helper()
	published := map[string][]rabbitmq.CloudEvent{}
	for again := true; again; {
		again = false
		jobs, err := job.GetAllJobs(inst)
		require.NoError(t, err)
		for _, j := range jobs {
			if done[j.ID()] || (j.WorkerType != WorkerFolderMoves && j.WorkerType != WorkerEvents) {
				continue
			}
			done[j.ID()], again = true, true
			ctx, cancel := job.NewTaskContext(j.WorkerType+"/0", j, inst)
			pub := &fakePublisher{}
			ctx.Publisher = pub
			if j.WorkerType == WorkerFolderMoves {
				require.NoError(t, workFolderMove(ctx))
			} else {
				require.NoError(t, workEvent(ctx))
			}
			cancel()
			for _, req := range pub.requests {
				event := req.Payload.(rabbitmq.CloudEvent)
				id := event.Data.(fileData).ID
				if (at.IsZero() || event.Time.Equal(at)) && !slices.ContainsFunc(published[id], func(e rabbitmq.CloudEvent) bool { return e.ID == event.ID }) {
					published[id] = append(published[id], event)
				}
			}
		}
	}
	return published
}

// The pointers of a folder moved into a drive are told, one by one, as the
// side service reads a folder moved at 88c8e78 (drive-events.ts: from has
// the instance and the folder of the file, and another drive).
func TestAFolderMovedIntoADriveTellsItsPointers(t *testing.T) {
	inst := pointerInstance(t)
	withDocsSender(t)
	inst.OIDCID = "alice-sub"
	s, root := ownedDrive(t, inst)
	fs := inst.VFS()
	plans, err := vfs.Mkdir(fs, "/Plans", nil)
	require.NoError(t, err)
	sub, err := vfs.Mkdir(fs, "/Plans/Sub", nil)
	require.NoError(t, err)
	inPlans := pointerFile(t, inst, plans.ID(), "Plan.docs-note", "plan-doc")
	inSub := pointerFile(t, inst, sub.ID(), "Sub.docs-note", "sub-doc")
	pointerFile(t, inst, consts.RootDirID, "Out.docs-note", "out-doc")
	pendingCopy(t, inst, plans.ID(), "Copy.docs-note", "plan-doc")
	owner := capture.Origin{Actor: capture.Actor{Owner: true}}
	done := map[string]bool{}

	from, known, err := DriveAbove(inst, plans.ID())
	require.NoError(t, err)
	require.True(t, known)
	require.Empty(t, from)
	dirID := root.ID()
	plans, err = vfs.ModifyDirMetadata(fs, plans, &vfs.DocPatch{DirID: &dirID})
	require.NoError(t, err)
	at := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	require.NoError(t, TellFolderMove(inst, plans.ID(), from, owner, at))
	events := runFolderMoves(t, inst, done, at)
	require.Len(t, events, 2, "the two pointers under the folder, not the copy nor the one out of it")
	require.Len(t, events[inSub.ID()], 1)
	require.Len(t, events[inPlans.ID()], 1)
	raw, err := json.Marshal(events[inPlans.ID()][0])
	require.NoError(t, err)
	var event struct {
		Type string         `json:"type"`
		Data map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(raw, &event))
	require.Equal(t, "com.twake.drive.file.moved.v1", event.Type)
	require.Equal(t, plans.ID(), event.Data["dir_id"])
	require.Equal(t, s.SID, event.Data["drive_id"])
	require.Equal(t, "Team", event.Data["drive_name"])
	require.Equal(t, "owner", event.Data["by"])
	require.Equal(t, "2026-12-27T10:00:00Z", event.Data["updated_at"])
	require.Equal(t, map[string]any{"id": inPlans.ID(), "instance": inst.Domain, "dir_id": plans.ID(), "name": "Plan.docs-note"},
		event.Data["from"], "the folder of the file is the one it left: its folder was moved")

	ids := map[string]string{}
	for id, evs := range events {
		ids[id] = evs[0].ID
	}

	// Out of the drive: from names the drive left.
	from, _, err = DriveAbove(inst, plans.ID())
	require.NoError(t, err)
	require.Equal(t, s.SID, from)
	dirID = consts.RootDirID
	plans, err = vfs.ModifyDirMetadata(fs, plans, &vfs.DocPatch{DirID: &dirID})
	require.NoError(t, err)
	require.NoError(t, TellFolderMove(inst, plans.ID(), from, owner, at.Add(time.Minute)))
	events = runFolderMoves(t, inst, done, at.Add(time.Minute))
	require.Len(t, events, 2)
	out := events[inPlans.ID()][0].Data.(fileData)
	require.Equal(t, s.SID, out.From.DriveID)
	require.Empty(t, out.DriveID)
	require.NotEqual(t, ids[inPlans.ID()], events[inPlans.ID()][0].ID, "another gesture, another event")

	// A folder that does not change drive, or a pointer in a drive inside the
	// folder, tells nothing.
	inner, err := vfs.Mkdir(fs, "/Plans/Inner", nil)
	require.NoError(t, err)
	pointerFile(t, inst, inner.ID(), "Inner.docs-note", "inner-doc")
	innerDrive := &sharing.Sharing{Owner: true, Active: true, Drive: true, Description: "Inner",
		Rules:   []sharing.Rule{{DocType: consts.Files, Values: []string{inner.ID()}}},
		Members: []sharing.Member{{Status: sharing.MemberStatusOwner, Instance: inst.PageURL("", nil), Email: "alice@example.com"}}}
	require.NoError(t, couchdb.CreateDoc(inst, innerDrive))
	require.NoError(t, TellFolderMove(inst, plans.ID(), "", owner, at.Add(2*time.Minute)))
	require.Empty(t, runFolderMoves(t, inst, done, at.Add(2*time.Minute)))
	dirID = root.ID()
	plans, err = vfs.ModifyDirMetadata(fs, plans, &vfs.DocPatch{DirID: &dirID})
	require.NoError(t, err)
	require.NoError(t, TellFolderMove(inst, plans.ID(), "", owner, at.Add(3*time.Minute)))
	events = runFolderMoves(t, inst, done, at.Add(3*time.Minute))
	require.Len(t, events, 2, "not the pointer of the drive inside the folder")

	// Without pointers.commands, nothing is pushed.
	conf := config.GetConfig()
	conf.PointerCommands = false
	defer func() { conf.PointerCommands = true }()
	require.NoError(t, TellFolderMove(inst, plans.ID(), "", owner, at.Add(4*time.Minute)))
	require.Empty(t, runFolderMoves(t, inst, done, at.Add(4*time.Minute)))
}

// A folder job reads the tree of the folder only: the pointers out of it, in
// a folder whose name starts like it, or in the trash, are not read. The
// files count against the page: with a single-file drive root, the tree
// still fits in one.
func TestAFolderMoveReadsItsTreeOnly(t *testing.T) {
	inst := pointerInstance(t)
	withDocsSender(t)
	page := lookupPageSize
	lookupPageSize = 5
	defer func() { lookupPageSize = page }()
	_, root := ownedDrive(t, inst)
	fs := inst.VFS()
	plans, err := vfs.Mkdir(fs, "/Plans", nil)
	require.NoError(t, err)
	sub, err := vfs.Mkdir(fs, "/Plans/Sub", nil)
	require.NoError(t, err)
	// Beside the folder once moved.
	sibling, err := vfs.Mkdir(fs, root.Fullpath+"/Plans-x", nil)
	require.NoError(t, err)
	inPlans := pointerFile(t, inst, plans.ID(), "Plan.docs-note", "plan-doc")
	inSub := pointerFile(t, inst, sub.ID(), "Sub.docs-note", "sub-doc")
	pointerFile(t, inst, sibling.ID(), "Sibling.docs-note", "sibling-doc")
	fileRoot := pointerFile(t, inst, plans.ID(), "Shared.docs-note", "shared-doc")
	_, err = (&sharing.Sharing{Drive: true, Owner: true, Active: true, Description: "Shared",
		Members: []sharing.Member{{Status: sharing.MemberStatusOwner, Instance: inst.PageURL("", nil), Email: "alice@example.com"}},
		Rules:   []sharing.Rule{{Title: "Shared", DocType: consts.Files, Values: []string{fileRoot.ID()}}}}).Create(inst)
	require.NoError(t, err)
	trashed := pointerFile(t, inst, plans.ID(), "Trashed.docs-note", "trashed-doc")
	_, err = vfs.TrashFile(fs, trashed)
	require.NoError(t, err)
	for _, doc := range []string{"a", "b", "c", "d", "e"} {
		pointerFile(t, inst, consts.RootDirID, doc+".docs-note", doc)
	}
	dirID := root.ID()
	plans, err = vfs.ModifyDirMetadata(fs, plans, &vfs.DocPatch{DirID: &dirID})
	require.NoError(t, err)
	at := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	require.NoError(t, TellFolderMove(inst, plans.ID(), "", capture.Origin{Actor: capture.Actor{Owner: true}}, at))
	events := runFolderMoves(t, inst, map[string]bool{}, at)
	require.Len(t, events, 2, "not the root of a single-file drive, which takes its drive with it")
	require.Contains(t, events, inPlans.ID())
	require.Contains(t, events, inSub.ID())
	jobs, err := job.GetAllJobs(inst)
	require.NoError(t, err)
	folderJobs := 0
	for _, j := range jobs {
		if j.WorkerType == WorkerFolderMoves {
			folderJobs++
		}
	}
	require.Equal(t, 1, folderJobs, "one page: the folder holds fewer documents than a page")
}

// The folders beside the one moved are not read, whatever their name: CouchDB
// sorts paths by case and accents first, so a range of paths would hold them.
func TestAFolderMoveReadsNoSibling(t *testing.T) {
	inst := pointerInstance(t)
	withDocsSender(t)
	_, root := ownedDrive(t, inst)
	fs := inst.VFS()
	plans, err := vfs.Mkdir(fs, "/Plans", nil)
	require.NoError(t, err)
	inPlans := pointerFile(t, inst, plans.ID(), "Plan.docs-note", "plan-doc")
	for i, name := range []string{"plans", "PLANS", "Pláns", "Plans&Co", "Plans+1", "Plans#2", "Plans~old", "Plans0"} {
		sibling, err := vfs.Mkdir(fs, root.Fullpath+"/"+name, nil)
		require.NoError(t, err)
		sub, err := vfs.Mkdir(fs, sibling.Fullpath+"/Sub", nil)
		require.NoError(t, err)
		pointerFile(t, inst, sub.ID(), "Sibling.docs-note", fmt.Sprintf("sibling-%d", i))
	}
	dirID := root.ID()
	plans, err = vfs.ModifyDirMetadata(fs, plans, &vfs.DocPatch{DirID: &dirID})
	require.NoError(t, err)
	at := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	require.NoError(t, TellFolderMove(inst, plans.ID(), "", capture.Origin{Actor: capture.Actor{Owner: true}}, at))
	events := runFolderMoves(t, inst, map[string]bool{}, at)
	require.Len(t, events, 1)
	require.Contains(t, events, inPlans.ID())
}

// The folders of the tree count against the page, as the files: three empty
// subfolders and a pointer take two pages of three.
func TestAFolderMoveCountsItsFolders(t *testing.T) {
	inst := pointerInstance(t)
	withDocsSender(t)
	page := lookupPageSize
	lookupPageSize = 3
	defer func() { lookupPageSize = page }()
	_, root := ownedDrive(t, inst)
	fs := inst.VFS()
	plans, err := vfs.Mkdir(fs, "/Plans", nil)
	require.NoError(t, err)
	for _, name := range []string{"A", "B", "C"} {
		_, err := vfs.Mkdir(fs, "/Plans/"+name, nil)
		require.NoError(t, err)
	}
	pointerFile(t, inst, plans.ID(), "Plan.docs-note", "plan-doc")
	dirID := root.ID()
	plans, err = vfs.ModifyDirMetadata(fs, plans, &vfs.DocPatch{DirID: &dirID})
	require.NoError(t, err)
	at := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	require.NoError(t, TellFolderMove(inst, plans.ID(), "", capture.Origin{Actor: capture.Actor{Owner: true}}, at))
	require.Len(t, runFolderMoves(t, inst, map[string]bool{}, at), 1)
	jobs, err := job.GetAllJobs(inst)
	require.NoError(t, err)
	// The broker of the test stack runs each job too: count the pages once.
	pages := map[string]bool{}
	for _, j := range jobs {
		if j.WorkerType == WorkerFolderMoves {
			pages[string(j.Message)] = true
		}
	}
	require.Len(t, pages, 2)
}

// A folder renamed while its jobs read it, or a subfolder not read yet, keeps
// all its pointers told: the reading follows the folders by ID, not by path.
func TestAFolderRenamedDuringItsReading(t *testing.T) {
	for _, tc := range []struct {
		name   string
		rename func(t *testing.T, fs vfs.VFS, zed *vfs.DirDoc, unread *vfs.DirDoc)
	}{
		{"the folder", func(t *testing.T, fs vfs.VFS, zed, _ *vfs.DirDoc) {
			name := "Abc"
			_, err := vfs.ModifyDirMetadata(fs, zed, &vfs.DocPatch{Name: &name})
			require.NoError(t, err)
		}},
		{"a subfolder not read yet", func(t *testing.T, fs vfs.VFS, _, unread *vfs.DirDoc) {
			name := "0" + unread.DocName
			_, err := vfs.ModifyDirMetadata(fs, unread, &vfs.DocPatch{Name: &name})
			require.NoError(t, err)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst := pointerInstance(t)
			withDocsSender(t)
			_, root := ownedDrive(t, inst)
			fs := inst.VFS()
			zed, err := vfs.Mkdir(fs, "/Zed", nil)
			require.NoError(t, err)
			var subs []*vfs.DirDoc
			pointers := map[string]string{}
			for _, name := range []string{"a", "b"} {
				sub, err := vfs.Mkdir(fs, "/Zed/"+name, nil)
				require.NoError(t, err)
				subs = append(subs, sub)
				pointers[sub.ID()] = pointerFile(t, inst, sub.ID(), name+".docs-note", name).ID()
			}
			slices.SortFunc(subs, func(a, b *vfs.DirDoc) int { return strings.Compare(a.ID(), b.ID()) })
			read, unread := subs[0], subs[1]
			dirID := root.ID()
			zed, err = vfs.ModifyDirMetadata(fs, zed, &vfs.DocPatch{DirID: &dirID})
			require.NoError(t, err)
			unread, err = fs.DirByID(unread.ID())
			require.NoError(t, err)
			tc.rename(t, fs, zed, unread)

			// The first page read the first subfolder: no job runs before the
			// rename, the next page is given its cursor.
			at := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
			raw, err := job.NewMessage(&folderMove{DirID: zed.ID(), Origin: capture.Origin{Actor: capture.Actor{Owner: true}},
				At: at, Gesture: "gesture", Reading: []readCursor{{DirID: zed.ID(), After: read.ID()}}})
			require.NoError(t, err)
			page := &job.Job{JobID: "page-2", Domain: inst.Domain, WorkerType: WorkerFolderMoves, Message: raw}
			ctx, cancel := job.NewTaskContext(WorkerFolderMoves+"/0", page, inst)
			require.NoError(t, workFolderMove(ctx))
			cancel()
			events := runFolderMoves(t, inst, map[string]bool{}, at)
			require.Len(t, events, 1, "the pointer of the subfolder not read yet")
			require.Contains(t, events, pointers[unread.ID()])
		})
	}
}

// A subfolder moved while its jobs read it is read to its end, and only its
// pointers still in the drive the folder entered are told. The job of its own
// move tells nothing when it stays in that drive. The page read before the
// move is given as its cursor: no job runs before the move.
func TestASubfolderMovedDuringItsReading(t *testing.T) {
	for _, tc := range []struct {
		name string
		to   func(root *vfs.DirDoc, other *vfs.DirDoc) string
		told int
	}{
		{"out of the drive", func(_, _ *vfs.DirDoc) string { return consts.RootDirID }, 0},
		{"within the drive", func(_, other *vfs.DirDoc) string { return other.ID() }, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst := pointerInstance(t)
			withDocsSender(t)
			_, root := ownedDrive(t, inst)
			fs := inst.VFS()
			zed, err := vfs.Mkdir(fs, "/Zed", nil)
			require.NoError(t, err)
			sub, err := vfs.Mkdir(fs, "/Zed/m", nil)
			require.NoError(t, err)
			var ids []string
			for _, doc := range []string{"1", "2", "3"} {
				ids = append(ids, pointerFile(t, inst, sub.ID(), doc+".docs-note", doc).ID())
			}
			slices.Sort(ids)
			other, err := vfs.Mkdir(fs, root.Fullpath+"/Other", nil)
			require.NoError(t, err)
			dirID := root.ID()
			zed, err = vfs.ModifyDirMetadata(fs, zed, &vfs.DocPatch{DirID: &dirID})
			require.NoError(t, err)

			sub, err = fs.DirByID(sub.ID())
			require.NoError(t, err)
			dest := tc.to(root, other)
			_, err = vfs.ModifyDirMetadata(fs, sub, &vfs.DocPatch{DirID: &dest})
			require.NoError(t, err)

			at := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
			raw, err := job.NewMessage(&folderMove{DirID: zed.ID(), Origin: capture.Origin{Actor: capture.Actor{Owner: true}},
				At: at, Gesture: "gesture", Reading: []readCursor{{DirID: zed.ID(), After: sub.ID()}, {DirID: sub.ID(), After: ids[0]}}})
			require.NoError(t, err)
			page := &job.Job{JobID: "page-2", Domain: inst.Domain, WorkerType: WorkerFolderMoves, Message: raw}
			ctx, cancel := job.NewTaskContext(WorkerFolderMoves+"/0", page, inst)
			require.NoError(t, workFolderMove(ctx))
			cancel()
			events := runFolderMoves(t, inst, map[string]bool{}, at)
			require.Len(t, events, tc.told)
			require.NotContains(t, events, ids[0])
		})
	}
}

// A folder job reads one page of pointers, then hands the rest to the next
// job: a retry sends the events of its page again, under the same IDs.
func TestAFolderMoveGoesPageByPage(t *testing.T) {
	inst := pointerInstance(t)
	withDocsSender(t)
	page := lookupPageSize
	lookupPageSize = 2
	defer func() { lookupPageSize = page }()
	_, root := ownedDrive(t, inst)
	fs := inst.VFS()
	plans, err := vfs.Mkdir(fs, "/Plans", nil)
	require.NoError(t, err)
	for _, doc := range []string{"a", "b", "c", "d", "e"} {
		pointerFile(t, inst, plans.ID(), doc+".docs-note", doc)
	}
	dirID := root.ID()
	plans, err = vfs.ModifyDirMetadata(fs, plans, &vfs.DocPatch{DirID: &dirID})
	require.NoError(t, err)
	at := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	require.NoError(t, TellFolderMove(inst, plans.ID(), "", capture.Origin{Actor: capture.Actor{Owner: true}}, at))

	jobs, err := job.GetAllJobs(inst)
	require.NoError(t, err)
	var first *job.Job
	for _, j := range jobs {
		if j.WorkerType == WorkerFolderMoves {
			first = j
		}
	}
	require.NotNil(t, first)
	// The first job, run twice as on a retry.
	for range 2 {
		ctx, cancel := job.NewTaskContext(WorkerFolderMoves+"/0", first, inst)
		require.NoError(t, workFolderMove(ctx))
		cancel()
	}
	done := map[string]bool{first.ID(): true}
	events := runFolderMoves(t, inst, done, at)
	require.Len(t, events, 5)
	for id, evs := range events {
		require.Len(t, evs, 1, "the same event ID for %s on each run", id)
	}
}
