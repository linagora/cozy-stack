package rag

import (
	"errors"
	"fmt"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/couchdb/revision"
)

// wakeUpMargin is how long after the reset time of a window a paused indexing
// wakes up: the clock of the quota service is not the one of the stack, and a
// window that has not reset yet would pause the indexing again.
var wakeUpMargin = time.Minute

// wakeUpTolerance is how much later than a new wake-up an existing one may fire
// and still cover it: the answers of one refusal give reset times a second
// apart, and they must not pile up one trigger per job.
const wakeUpTolerance = time.Minute

// reconcileAdmissionEvery is the number of files a walk goes through between two
// questions to the quota service: the walk of a whole Drive is as long as many
// batches of the changes feed.
var reconcileAdmissionEvery = BatchSize

// errIndexingPaused ends the walk of a folder whose next files the quota service
// refuses: they wait for the wake-up.
var errIndexingPaused = errors.New("indexing paused until the quota resets")

// admitBatch asks the quota service whether a batch of the indexing may start.
// When it refuses, the batch is not started and false is returned: nothing was
// done with its files, so none is lost, and the job ends without failing. A
// wake-up is set after the reset time, which runs the job again.
func (ctx *indexContext) admitBatch() (bool, error) {
	refusal := Admit(ctx.jobCtx, ctx.inst, ctx.logger, AdmitIndexing)
	if refusal == nil {
		return true, nil
	}
	wakesUpAt, err := setWakeUp(ctx.inst, ctx.msg, refusal)
	if err != nil {
		return false, retryable(fmt.Errorf("cannot set the wake-up of the paused indexing: %w", err))
	}
	ctx.logger.Infof("indexing waits for the quota: %s It wakes up at %s", refusal, wakesUpAt.Format(time.RFC3339))
	return false, nil
}

// maxRemovalWindows bounds the windows of the changes feed that one job goes
// through for the removals. When they are not at the end of the feed by then, the
// job pushes another one.
const maxRemovalWindows = 50

// removalsAhead tells whether the removals have gone further in the changes feed
// than the checkpoint. The batches follow the checkpoint, and may go past a
// position of the removals that was left behind.
func removalsAhead(cp couchdb.Checkpoint) bool {
	return revision.Generation(cp.RemovalsSeq) > revision.Generation(cp.LastSeq)
}

// removalsPosition is where the removals go on from in the changes feed: their
// own position when it is ahead of the checkpoint, the checkpoint otherwise.
func removalsPosition(cp couchdb.Checkpoint) string {
	if removalsAhead(cp) {
		return cp.RemovalsSeq
	}
	return cp.LastSeq
}

// applyRemovals goes through the changes of the feed from the position of the
// removals, and does what takes files off openRAG: the files deleted or trashed,
// the ones that left every knowledge base, the files of a folder that was
// trashed or moved out of them. Removing is no model work, and a user who
// deletes a file does not want it to stay on openRAG because the quota refuses
// the batches, which can be for weeks, or because a file keeps a batch from
// moving on. So the removals have a position of their own, which the job saves
// in the checkpoint (RemovalsSeq) when it is ahead of it, and go through the
// feed whether the batch is admitted or not. What sends a file, and what moves a
// file between knowledge bases, is left to the batch.
//
// The batches do the removals of their changes too, when they run: they find
// nothing to do there. A removal that fails on a transient error keeps the
// position where it was, to be tried again; a failure that cannot be fixed is
// logged and skipped, as the batches do.
func (ctx *indexContext) applyRemovals(cp couchdb.Checkpoint, feed *couchdb.ChangesResponse) (couchdb.Checkpoint, error) {
	ctx.removalsOnly = true
	defer func() { ctx.removalsOnly = false }()

	position := removalsPosition(cp)
	window := feed
	if position != cp.LastSeq {
		// Ahead of the checkpoint: the batch's changes are not where to start
		window = nil
	}
	var failure error
	more := false
	for i := 0; i < maxRemovalWindows; i++ {
		if window == nil {
			var err error
			if window, err = callChangesFeed(ctx.inst, consts.Files, position); err != nil {
				failure = retryable(err)
				break
			}
		}
		if failure = ctx.removeInWindow(window); failure != nil {
			break
		}
		position = window.LastSeq
		more = window.Pending > 0
		if !more {
			break
		}
		window = nil
	}

	if position != removalsPosition(cp) {
		cp.RemovalsSeq = position
		if err := couchdb.SaveCheckpoint(ctx.inst, consts.Files, checkpointDocID, cp); err != nil {
			failure = errors.Join(failure, err)
		}
		ctx.logger.Debugf("removals gone through up to %s, the checkpoint being at %s", position, cp.LastSeq)
	}
	if more && failure == nil {
		ctx.logger.Infof("the removals are not at the end of the changes feed: pushing another rag-index job")
		_ = pushJob(ctx.inst, IndexMessage{Doctype: consts.Files})
	}
	return cp, failure
}

// removeInWindow applies the removals of the changes of a window of the feed.
func (ctx *indexContext) removeInWindow(window *couchdb.ChangesResponse) error {
	for _, change := range window.Results {
		err := ctx.handleChange(change)
		switch {
		case err == nil || isSkipped(err):
		case isRetryable(err):
			ctx.logger.Warnf("removal of %s failed on a transient error, to be tried again: %s", change.DocID, err)
			return err
		default:
			ctx.logger.Warnf("removal of %s skipped: %s", change.DocID, err)
		}
	}
	return nil
}

// setWakeUp sets an @at trigger that pushes the job again after the reset time
// of the refusal, with a margin, and returns when it fires. An absolute time
// holds when the stack restarts. The jobs the changes wake up while the quota
// refuses are refused too, so a wake-up that fires early enough for the new one
// is kept instead of adding another: one per job would pile up for a month. A
// wake-up whose time has passed is not kept: the scheduler fires it at once, or
// it dropped it, and it no longer waits for anything.
func setWakeUp(inst *instance.Instance, msg IndexMessage, refusal *RefusalError) (time.Time, error) {
	now := time.Now()
	delay := time.Duration(refusal.RetryAfterSeconds)*time.Second + wakeUpMargin
	at := now.Add(delay).UTC().Truncate(time.Second).Add(time.Second)

	triggers, err := job.System().GetAllTriggers(inst)
	if err != nil {
		return at, err
	}
	for _, trigger := range triggers {
		infos := trigger.Infos()
		if infos.Type != "@at" || infos.WorkerType != workerType {
			continue
		}
		var existing IndexMessage
		if err := infos.Message.Unmarshal(&existing); err != nil || existing != msg {
			continue
		}
		when, err := time.Parse(time.RFC3339, infos.Arguments)
		if err == nil && when.After(now) && !when.After(at.Add(wakeUpTolerance)) {
			return when, nil
		}
	}

	wakeUp, err := job.NewTrigger(inst, job.TriggerInfos{
		Type:       "@at",
		WorkerType: workerType,
		Arguments:  at.Format(time.RFC3339),
	}, msg)
	if err != nil {
		return at, err
	}
	return at, job.System().AddTrigger(wakeUp)
}
