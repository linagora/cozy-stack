package rag_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/rag"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testWakeUpMargin is what the tests make a paused indexing wait after the reset
// time of the quota.
const testWakeUpMargin = 90 * time.Second

// wakeUp is a trigger that the stack set to wake the indexing up.
type wakeUp struct {
	At      time.Time
	Message rag.IndexMessage
}

// wakeUps returns the @at triggers of the rag-index worker of the instance,
// the earliest first.
func wakeUps(t *testing.T, r *ragTest) []wakeUp {
	t.Helper()
	triggers, err := job.System().GetAllTriggers(r.inst)
	require.NoError(t, err)
	var wakeUps []wakeUp
	for _, trigger := range triggers {
		infos := trigger.Infos()
		if infos.Type != "@at" || infos.WorkerType != "rag-index" {
			continue
		}
		at, err := time.Parse(time.RFC3339, infos.Arguments)
		require.NoError(t, err)
		var msg rag.IndexMessage
		require.NoError(t, infos.Message.Unmarshal(&msg))
		wakeUps = append(wakeUps, wakeUp{At: at, Message: msg})
	}
	slices.SortFunc(wakeUps, func(a, b wakeUp) int { return a.At.Compare(b.At) })
	return wakeUps
}

// pushedIndexJobs returns the messages of the rag-index jobs that the job
// system has taken: the real jobs, which the no-op worker of the tests runs.
func pushedIndexJobs(t *testing.T, r *ragTest) []rag.IndexMessage {
	t.Helper()
	var jobs []job.Job
	require.NoError(t, couchdb.GetAllDocs(r.inst, consts.Jobs, &couchdb.AllDocsRequest{}, &jobs))
	var messages []rag.IndexMessage
	for _, j := range jobs {
		if j.WorkerType != "rag-index" {
			continue
		}
		var msg rag.IndexMessage
		require.NoError(t, j.Message.Unmarshal(&msg))
		messages = append(messages, msg)
	}
	return messages
}

// resetsIn is a reset time as the quota service writes it: UTC, whole seconds.
func resetsIn(d time.Duration) string {
	return time.Now().Add(d).UTC().Format(time.RFC3339)
}

// indexedKnowledgeBase has the folder /KB, with a.txt, indexed for an assistant,
// and a quota service that admits everything.
func indexedKnowledgeBase(t *testing.T) (*ragTest, *rag.FakeQuotaService) {
	t.Helper()
	r := newRAGTest(t)
	quota := useQuotaService(t)
	t.Cleanup(rag.SetWakeUpMarginForTest(testWakeUpMargin))
	kb := r.mkdir("/KB")
	r.writeFile("/KB/a.txt", "alpha")
	r.addAssistant("KB assistant", kb.DocID)
	r.runUntilSettled()
	return r, quota
}

func runIndexJob(t *testing.T, r *ragTest, msg rag.IndexMessage) {
	t.Helper()
	require.NoError(t, rag.Index(context.Background(), r.inst, rag.TestingLogger(), msg, nil))
}

func TestIndexWaitsForTheQuotaAndLosesNoFile(t *testing.T) {
	r, quota := indexedKnowledgeBase(t)
	lastSeq, retries := r.checkpoint()
	require.NotEmpty(t, lastSeq)
	c := r.writeFile("/KB/c.txt", "gamma")
	d := r.writeFile("/KB/d.txt", "delta")
	quota.Refuse("background", resetsIn(2*time.Hour), 7200)
	asked := quota.Asked("cozy-stack.indexing")
	refused := admissions(rag.AdmitIndexing, "refused")

	before := time.Now()
	require.NoError(t, r.index(), "waiting for the quota is not a failure: the job does not fail, so it is not replayed")
	after := time.Now()

	assert.Equal(t, asked+1, quota.Asked("cozy-stack.indexing"), "asked once for the batch")
	assert.Equal(t, refused+1, admissions(rag.AdmitIndexing, "refused"))
	assert.Zero(t, r.uploads(c))
	assert.Zero(t, r.uploads(d))
	seq, tries := r.checkpoint()
	assert.Equal(t, lastSeq, seq, "the checkpoint stays where it was: no file is lost")
	assert.Equal(t, retries, tries, "and no attempt of the batch is spent")
	wake := wakeUps(t, r)
	require.Len(t, wake, 1)
	assert.Equal(t, rag.IndexMessage{Doctype: consts.Files}, wake[0].Message, "the job the changes feed trigger pushes")
	assert.WithinRange(t, wake[0].At,
		before.Add(2*time.Hour+testWakeUpMargin-time.Second), after.Add(2*time.Hour+testWakeUpMargin+time.Second),
		"after the reset, with a margin: the quota service and the stack do not have the same clock")

	// The quota is back: the wake-up pushes that job, which indexes what waited
	quota.Admit()
	runIndexJob(t, r, wake[0].Message)
	assert.Equal(t, 1, r.uploads(c))
	assert.Equal(t, 1, r.uploads(d))
	seq, _ = r.checkpoint()
	assert.NotEqual(t, lastSeq, seq, "the checkpoint moves once the batch is done")
}

// The files written while the quota refuses wait with the others, and every
// job the changes wake up asks again.
func TestIndexKeepsOneWakeUpWhileTheQuotaRefuses(t *testing.T) {
	r, quota := indexedKnowledgeBase(t)
	lastSeq, _ := r.checkpoint()
	quota.Refuse("week", resetsIn(3*24*time.Hour), 3*24*3600)

	var files []*vfs.FileDoc
	for _, name := range []string{"c", "d", "e"} {
		files = append(files, r.writeFile("/KB/"+name+".txt", name))
		require.NoError(t, r.index())
	}

	assert.Len(t, wakeUps(t, r), 1, "one wake-up for the same reset, not one per job")
	seq, _ := r.checkpoint()
	assert.Equal(t, lastSeq, seq)

	quota.Admit()
	require.NoError(t, r.index())
	for _, file := range files {
		assert.Equal(t, 1, r.uploads(file), file.DocName+" is indexed once")
	}
}

// A refusal that resets sooner than the wake-up that is set needs its own: a
// level the user got, a top-up of the organization.
func TestIndexWakesUpAtTheEarliestReset(t *testing.T) {
	r, quota := indexedKnowledgeBase(t)
	r.writeFile("/KB/c.txt", "gamma")

	quota.Refuse("year", resetsIn(48*time.Hour), 48*3600)
	require.NoError(t, r.index())
	quota.Refuse("session", resetsIn(2*time.Hour), 7200)
	require.NoError(t, r.index())
	// The one that is set for the session covers a refusal of the same window
	require.NoError(t, r.index())

	wake := wakeUps(t, r)
	require.Len(t, wake, 2)
	assert.WithinDuration(t, time.Now().Add(2*time.Hour+testWakeUpMargin), wake[0].At, time.Minute)
	assert.WithinDuration(t, time.Now().Add(48*time.Hour+testWakeUpMargin), wake[1].At, time.Minute)
}

// The wake-up is a real trigger: it pushes the job when the reset time has
// passed.
func TestIndexWakeUpPushesTheJobWhenTheQuotaIsBack(t *testing.T) {
	r, quota := indexedKnowledgeBase(t)
	t.Cleanup(rag.SetWakeUpMarginForTest(0))
	r.writeFile("/KB/c.txt", "gamma")
	quota.Refuse("session", resetsIn(time.Second), 1)
	require.Empty(t, pushedIndexJobs(t, r))

	require.NoError(t, r.index())

	require.Eventually(t, func() bool {
		return slices.Contains(pushedIndexJobs(t, r), rag.IndexMessage{Doctype: consts.Files})
	}, 30*time.Second, 100*time.Millisecond, "the trigger pushes the job of the changes feed")
}

// Admission is asked for a batch, so a run that has nothing to index does not
// ask.
func TestIndexAsksAdmissionOnlyForABatch(t *testing.T) {
	r, quota := indexedKnowledgeBase(t)
	asked := quota.Asked("cozy-stack.indexing")

	require.NoError(t, r.index())

	assert.Equal(t, asked, quota.Asked("cozy-stack.indexing"), "nothing changed since the checkpoint")
}

func TestIndexGoesOnWithoutAnAnswerOfTheQuotaService(t *testing.T) {
	r, quota := indexedKnowledgeBase(t)
	c := r.writeFile("/KB/c.txt", "gamma")
	quota.Answer(http.StatusServiceUnavailable, `{"status":"unavailable"}`)
	failed := admissions(rag.AdmitIndexing, "error")

	require.NoError(t, r.index())

	assert.Equal(t, 1, r.uploads(c), "the batch is not stopped by a quota service that is down")
	assert.Empty(t, wakeUps(t, r))
	assert.Equal(t, failed+1, admissions(rag.AdmitIndexing, "error"))
}

// Removing what a user no longer shares from openRAG is not model work: it does
// not wait for the quota.
func TestIndexStillRemovesTheWorkspaceOfADeletedAssistantWhileTheQuotaRefuses(t *testing.T) {
	r := newRAGTest(t)
	quota := useQuotaService(t)
	t.Cleanup(rag.SetWakeUpMarginForTest(testWakeUpMargin))
	kb := r.mkdir("/KB")
	a := r.writeFile("/KB/a.txt", "alpha")
	assistant := r.addAssistant("KB assistant", kb.DocID)
	r.runUntilSettled()
	require.True(t, r.fake.HasWorkspace(kb.DocID))
	_, indexed := r.fake.File(a.DocID)
	require.True(t, indexed)

	r.deleteAssistant(assistant)
	quota.Refuse("background", resetsIn(2*time.Hour), 7200)
	require.NoError(t, r.index())

	assert.False(t, r.fake.HasWorkspace(kb.DocID), "the workspace is gone")
	_, indexed = r.fake.File(a.DocID)
	assert.False(t, indexed, "and the file with it: no other folder holds it")
}

// Taking files off openRAG is no model work: while a batch waits, what removes
// files does not wait, and what sends a file does. A user who deletes a file, or
// moves it out of the knowledge base, does not want it to stay there for weeks.
func TestIndexAppliesTheRemovalsWhileTheQuotaRefuses(t *testing.T) {
	r, quota := indexedKnowledgeBase(t)
	a, err := r.inst.VFS().FileByPath("/KB/a.txt")
	require.NoError(t, err)
	b := r.writeFile("/KB/b.txt", "beta")
	moved := r.writeFile("/KB/moved.txt", "mu")
	sub := r.mkdir("/KB/sub")
	inSub := r.writeFile("/KB/sub/s.txt", "sigma")
	other := r.mkdir("/Other")
	require.NoError(t, r.index())
	for _, doc := range []*vfs.FileDoc{a, b, moved, inSub} {
		_, ok := r.fake.File(doc.DocID)
		require.True(t, ok, doc.DocName+" is indexed")
	}
	indexed, _ := r.fake.File(b.DocID)
	lastSeq, retries := r.checkpoint()

	// A file is trashed, one leaves the knowledge base, a folder is trashed, one
	// file changes and another is new
	_, err = vfs.TrashFile(r.inst.VFS(), a)
	require.NoError(t, err)
	_, err = vfs.ModifyFileMetadata(r.inst.VFS(), moved, &vfs.DocPatch{DirID: &other.DocID})
	require.NoError(t, err)
	_, err = vfs.TrashDir(r.inst.VFS(), sub)
	require.NoError(t, err)
	r.rewriteFile("/KB/b.txt", "beta, second version")
	c := r.writeFile("/KB/c.txt", "gamma")
	quota.Refuse("background", resetsIn(2*time.Hour), 7200)

	require.NoError(t, r.index())

	for _, doc := range []*vfs.FileDoc{a, moved, inSub} {
		_, ok := r.fake.File(doc.DocID)
		assert.False(t, ok, doc.DocName+" is off openRAG: that does not wait for the quota")
	}
	still, ok := r.fake.File(b.DocID)
	require.True(t, ok)
	assert.Equal(t, indexed.MD5, still.MD5, "the new version of b.txt is sent when the quota is back")
	assert.Zero(t, r.uploads(c), "so is the new file")
	seq, tries := r.checkpoint()
	assert.Equal(t, lastSeq, seq, "the batch is still to do")
	assert.Equal(t, retries, tries)
	require.Len(t, wakeUps(t, r), 1)

	// The wake-up runs the batch again: the removals find nothing to do, and the
	// files that waited are sent
	quota.Admit()
	runIndexJob(t, r, rag.IndexMessage{Doctype: consts.Files})
	updated, ok := r.fake.File(b.DocID)
	require.True(t, ok)
	assert.NotEqual(t, indexed.MD5, updated.MD5)
	assert.Equal(t, 1, r.uploads(c))
	for _, doc := range []*vfs.FileDoc{a, moved, inSub} {
		_, ok := r.fake.File(doc.DocID)
		assert.False(t, ok, doc.DocName+" stays off openRAG")
	}
}

// removalsSeq reads the position of the removals in the checkpoint document,
// empty when they are not ahead of the checkpoint.
func (r *ragTest) removalsSeq() string {
	r.t.Helper()
	doc, err := couchdb.GetLocal(r.inst, consts.Files, "rag-index")
	if couchdb.IsNotFoundError(err) {
		return ""
	}
	require.NoError(r.t, err)
	seq, _ := doc["removals_seq"].(string)
	return seq
}

// Taking a file off openRAG waits for nothing, at whatever point of the changes
// feed it was deleted: the removals have a position of their own, and go through
// the whole feed while the batch waits, not only its first changes.
func TestIndexRemovesAFileDeletedAfterTheFirstBatchWhileTheQuotaRefuses(t *testing.T) {
	r, quota := indexedKnowledgeBase(t)
	a, err := r.inst.VFS().FileByPath("/KB/a.txt")
	require.NoError(t, err)
	_, ok := r.fake.File(a.DocID)
	require.True(t, ok)
	lastSeq, retries := r.checkpoint()
	require.Empty(t, r.removalsSeq())
	quota.Refuse("background", resetsIn(2*time.Hour), 7200)

	// A batch goes through 5 changes at once here. There are far more changes
	// than that, then the file is deleted: its change comes after the first batch,
	// whatever the order in which CouchDB gives the changes of its shards.
	t.Cleanup(rag.SetChangesWindowForTest(5))
	var added []*vfs.FileDoc
	for i := 0; i < 40; i++ {
		added = append(added, r.writeFile(fmt.Sprintf("/KB/new-%03d.txt", i), "text"))
	}
	_, err = vfs.TrashFile(r.inst.VFS(), a)
	require.NoError(t, err)

	require.NoError(t, r.index())

	_, ok = r.fake.File(a.DocID)
	assert.False(t, ok, "off openRAG at once, however many changes come before its deletion")
	seq, tries := r.checkpoint()
	assert.Equal(t, lastSeq, seq, "the batch that waits stays where it is")
	assert.Equal(t, retries, tries)
	assert.NotEmpty(t, r.removalsSeq(), "the removals went on, ahead of the batch")
	assert.Zero(t, r.uploads(added[0]), "and the new files wait")
	assert.Zero(t, r.uploads(added[len(added)-1]))

	// A later deletion is taken from the position of the removals
	second := added[3]
	_, err = vfs.TrashFile(r.inst.VFS(), second)
	require.NoError(t, err)
	require.NoError(t, r.index())
	assert.Zero(t, r.uploads(second), "never indexed, so there is nothing to remove")
	assert.Equal(t, 1, len(wakeUps(t, r)), "the same wake-up is kept")

	// The quota is back: the batches go through the feed, and meet the removals
	quota.Admit()
	for range 12 {
		require.NoError(t, r.index())
	}
	for _, doc := range []*vfs.FileDoc{added[0], added[len(added)-1]} {
		assert.Equal(t, 1, r.uploads(doc), doc.DocName+" is indexed once")
	}
	assert.Zero(t, r.uploads(second), "a file that was deleted is not indexed")
	assert.Empty(t, r.removalsSeq(), "the removals are where the checkpoint is: nothing is kept")
	_, ok = r.fake.File(a.DocID)
	assert.False(t, ok)
}

// The same with the real size of a batch: a file deleted after the first 100
// changes, while the quota refuses, leaves openRAG at once. There are three
// batches of changes before the deletion, so that it is far after the first 100
// whatever the order in which CouchDB gives the changes of its shards.
func TestIndexRemovesAFileDeletedAfterTheFirst100ChangesWhileTheQuotaRefuses(t *testing.T) {
	r, quota := indexedKnowledgeBase(t)
	a, err := r.inst.VFS().FileByPath("/KB/a.txt")
	require.NoError(t, err)
	lastSeq, _ := r.checkpoint()
	quota.Refuse("background", resetsIn(2*time.Hour), 7200)
	for i := 0; i < 3*rag.BatchSize; i++ {
		r.writeFile(fmt.Sprintf("/KB/new-%03d.txt", i), "text")
	}
	_, err = vfs.TrashFile(r.inst.VFS(), a)
	require.NoError(t, err)

	require.NoError(t, r.index())

	_, ok := r.fake.File(a.DocID)
	assert.False(t, ok, "off openRAG at once")
	seq, _ := r.checkpoint()
	assert.Equal(t, lastSeq, seq, "the batch that waits stays where it is")
	assert.NotEmpty(t, r.removalsSeq())
}

// The removals do not wait for the batch before them, even when the quota
// admits it: a file that fails keeps its batch to be replayed, and a deletion
// after it is not held back.
func TestIndexRemovesAFileEvenWhenTheBatchBeforeItFails(t *testing.T) {
	r, _ := indexedKnowledgeBase(t)
	a, err := r.inst.VFS().FileByPath("/KB/a.txt")
	require.NoError(t, err)
	lastSeq, _ := r.checkpoint()
	bad := r.writeFile("/KB/bad.txt", "the upload of this file fails")
	badUpload := "/indexer/partition/" + r.inst.Domain + "/file/" + bad.DocID
	r.fake.Fail = func(method, path string) int {
		if method == http.MethodPost && path == badUpload {
			return http.StatusInternalServerError
		}
		return 0
	}
	t.Cleanup(rag.SetChangesWindowForTest(5))
	for i := 0; i < 40; i++ {
		r.writeFile(fmt.Sprintf("/KB/new-%03d.txt", i), "text")
	}
	_, err = vfs.TrashFile(r.inst.VFS(), a)
	require.NoError(t, err)

	err = r.index()

	require.Error(t, err, "the batch with the file that fails is replayed")
	assert.True(t, rag.IsRetryableForTest(err))
	seq, tries := r.checkpoint()
	assert.Equal(t, lastSeq, seq)
	assert.Equal(t, 1, tries)
	_, ok := r.fake.File(a.DocID)
	assert.False(t, ok, "the deletion does not wait for the replays")
}

// A wake-up whose time has passed waits for nothing: the scheduler fires it at
// once, or dropped it (the in-memory one drops a trigger that is more than a
// day late). It does not stand for the one the paused indexing needs.
func TestIndexSetsANewWakeUpWhenTheOneThatIsSetIsOver(t *testing.T) {
	r, quota := indexedKnowledgeBase(t)
	r.writeFile("/KB/c.txt", "gamma")
	over, err := job.NewTrigger(r.inst, job.TriggerInfos{
		Type:       "@at",
		WorkerType: "rag-index",
		Arguments:  time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339),
	}, rag.IndexMessage{Doctype: consts.Files})
	require.NoError(t, err)
	require.NoError(t, job.System().AddTrigger(over))
	quota.Refuse("week", resetsIn(2*time.Hour), 7200)

	require.NoError(t, r.index())

	var waiting []wakeUp
	for _, w := range wakeUps(t, r) {
		if w.At.After(time.Now()) {
			waiting = append(waiting, w)
		}
	}
	require.Len(t, waiting, 1, "a wake-up that waits for the reset is set")
	assert.WithinDuration(t, time.Now().Add(2*time.Hour+testWakeUpMargin), waiting[0].At, time.Minute)
}

// The initial indexing of a new knowledge base folder is a walk of the folder,
// in a job of its own: it waits like the batch of the changes feed, with its own
// wake-up.
func TestReconcileWaitsForTheQuotaAndLosesNoFile(t *testing.T) {
	r := newRAGTest(t)
	quota := useQuotaService(t)
	t.Cleanup(rag.SetWakeUpMarginForTest(testWakeUpMargin))
	kb := r.mkdir("/KB")
	a := r.writeFile("/KB/a.txt", "alpha")
	b := r.writeFile("/KB/b.txt", "beta")
	r.addAssistant("KB assistant", kb.DocID)
	// The job of the changes feed creates the workspace, and pushes the job that
	// walks the folder
	require.NoError(t, r.index())
	require.Equal(t, []string{kb.DocID}, r.drainReconcileJobs())
	walk := rag.IndexMessage{Doctype: consts.Files, ReconcileDirID: kb.DocID}
	quota.Refuse("background", resetsIn(2*time.Hour), 7200)

	runIndexJob(t, r, walk)

	assert.Zero(t, r.uploads(a))
	assert.Zero(t, r.uploads(b))
	wake := wakeUps(t, r)
	require.Len(t, wake, 1)
	assert.Equal(t, walk, wake[0].Message, "the wake-up pushes the same walk")

	quota.Admit()
	runIndexJob(t, r, wake[0].Message)
	assert.Equal(t, 1, r.uploads(a))
	assert.Equal(t, 1, r.uploads(b))
}

// A walk can be long (a whole Drive), so it asks again every batch of files, and
// goes on from the start after the pause: what was done is up to date and not
// uploaded again.
func TestReconcileAsksAgainEveryBatchOfFiles(t *testing.T) {
	r := newRAGTest(t)
	quota := useQuotaService(t)
	t.Cleanup(rag.SetWakeUpMarginForTest(testWakeUpMargin))
	t.Cleanup(rag.SetReconcileAdmissionEveryForTest(2))
	kb := r.mkdir("/KB")
	var files []*vfs.FileDoc
	for _, name := range []string{"a", "b", "c", "d", "e"} {
		files = append(files, r.writeFile("/KB/"+name+".txt", name))
	}
	r.addAssistant("KB assistant", kb.DocID)
	require.NoError(t, r.index())
	require.Equal(t, []string{kb.DocID}, r.drainReconcileJobs())
	walk := rag.IndexMessage{Doctype: consts.Files, ReconcileDirID: kb.DocID}
	asked := quota.Asked("cozy-stack.indexing")
	// Room for the first batch of files only
	quota.RefuseAfter(1, "background", resetsIn(time.Hour), 3600)

	runIndexJob(t, r, walk)

	assert.Equal(t, asked+2, quota.Asked("cozy-stack.indexing"), "before the first file and before the third")
	done := 0
	for _, file := range files {
		done += r.uploads(file)
	}
	assert.Equal(t, 2, done, "the first batch of files is indexed, then the walk waits")
	wake := wakeUps(t, r)
	require.Len(t, wake, 1)
	assert.Equal(t, walk, wake[0].Message)

	quota.Admit()
	runIndexJob(t, r, wake[0].Message)
	for _, file := range files {
		assert.Equal(t, 1, r.uploads(file), file.DocName+" is indexed once, none is lost")
	}
}

// With the indexer, the stack publishes the messages it asks for: none goes out
// while the quota refuses, and the wake-ups bring them.
func TestBrokerPublishesNothingWhileTheQuotaRefuses(t *testing.T) {
	r := newRAGTest(t)
	enableBroker(t)
	quota := useQuotaService(t)
	t.Cleanup(rag.SetWakeUpMarginForTest(testWakeUpMargin))
	pub := &recordingPublisher{}
	kb := r.mkdir("/KB")
	inKB := r.writeFile("/KB/a.txt", "alpha")
	r.addAssistant("KB assistant", kb.DocID)
	quota.Refuse("background", resetsIn(time.Hour), 3600)

	r.settleWith(pub)

	assert.Empty(t, pub.msgs, "nothing for the indexer")
	assert.True(t, r.fake.HasWorkspace(kb.DocID), "the workspaces are still reconciled: that is no model work")
	wake := wakeUps(t, r)
	require.Len(t, wake, 2, "the job of the changes feed and the walk of the folder wait")
	assert.ElementsMatch(t, []rag.IndexMessage{
		{Doctype: consts.Files},
		{Doctype: consts.Files, ReconcileDirID: kb.DocID},
	}, []rag.IndexMessage{wake[0].Message, wake[1].Message})

	quota.Admit()
	for _, w := range wake {
		require.NoError(t, rag.Index(context.Background(), r.inst, rag.TestingLogger(), w.Message, pub))
	}
	assert.Contains(t, pub.fileIDs(), inKB.DocID)
}

// The indexer is told that a file is gone, as that is no model work, and not
// about a file that is new.
func TestBrokerStillPublishesTheRemovalsWhileTheQuotaRefuses(t *testing.T) {
	r := newRAGTest(t)
	enableBroker(t)
	quota := useQuotaService(t)
	t.Cleanup(rag.SetWakeUpMarginForTest(testWakeUpMargin))
	pub := &recordingPublisher{}
	kb := r.mkdir("/KB")
	a := r.writeFile("/KB/a.txt", "alpha")
	r.addAssistant("KB assistant", kb.DocID)
	r.settleWith(pub)
	require.Contains(t, pub.fileIDs(), a.DocID)
	messagesFor := func(fileID string) int {
		n := 0
		for _, msg := range pub.msgs {
			if msg["file_id"] == fileID {
				n++
			}
		}
		return n
	}
	before := messagesFor(a.DocID)

	_, err := vfs.TrashFile(r.inst.VFS(), a)
	require.NoError(t, err)
	c := r.writeFile("/KB/c.txt", "gamma")
	quota.Refuse("background", resetsIn(time.Hour), 3600)
	require.NoError(t, rag.Index(context.Background(), r.inst, rag.TestingLogger(), rag.IndexMessage{Doctype: consts.Files}, pub))

	assert.Equal(t, before+1, messagesFor(a.DocID), "the indexer is told that the file is gone")
	assert.Zero(t, messagesFor(c.DocID), "and nothing is sent for the new file")
}

// The same at any point of the feed, with the indexer too.
func TestBrokerPublishesTheRemovalOfAFileDeletedAfterTheFirstBatchWhileTheQuotaRefuses(t *testing.T) {
	r := newRAGTest(t)
	enableBroker(t)
	quota := useQuotaService(t)
	t.Cleanup(rag.SetWakeUpMarginForTest(testWakeUpMargin))
	pub := &recordingPublisher{}
	kb := r.mkdir("/KB")
	a := r.writeFile("/KB/a.txt", "alpha")
	r.addAssistant("KB assistant", kb.DocID)
	r.settleWith(pub)
	messagesFor := func(fileID string) int {
		n := 0
		for _, msg := range pub.msgs {
			if msg["file_id"] == fileID {
				n++
			}
		}
		return n
	}
	before := messagesFor(a.DocID)
	quota.Refuse("background", resetsIn(time.Hour), 3600)
	t.Cleanup(rag.SetChangesWindowForTest(5))
	for i := 0; i < 40; i++ {
		r.writeFile(fmt.Sprintf("/KB/new-%03d.txt", i), "text")
	}
	_, err := vfs.TrashFile(r.inst.VFS(), a)
	require.NoError(t, err)
	published := len(pub.msgs)

	require.NoError(t, rag.Index(context.Background(), r.inst, rag.TestingLogger(), rag.IndexMessage{Doctype: consts.Files}, pub))

	assert.Equal(t, before+1, messagesFor(a.DocID), "the indexer is told that the file is gone")
	assert.Equal(t, published+1, len(pub.msgs), "and of nothing else")
}
