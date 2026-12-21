package sharingactivity

import (
	"context"
	"errors"
	"runtime"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
)

// WorkerPurge deletes the old documents of the journal. It runs every day while
// documents remain.
const WorkerPurge = "sharing-activity-purge"

const (
	// retention is how long a document stays in the journal.
	retention = 15 * 24 * time.Hour

	purgeDelay = 24 * time.Hour

	// duePurge is the age of a purge trigger that fires now: the scheduler can
	// be a second early.
	duePurge = purgeDelay - time.Minute

	// stalePurge is the age of a purge trigger that is considered lost, e.g.
	// after Redis lost its entry.
	stalePurge = purgeDelay + time.Hour

	purgeBatch = 100
)

func init() {
	job.AddWorker(&job.WorkerConfig{
		WorkerType:   WorkerPurge,
		Concurrency:  runtime.NumCPU(),
		MaxExecCount: 5,
		Reserved:     true,
		Timeout:      5 * time.Minute,
		// 10, 20, 40 and 80 s, enough for a short outage of CouchDB.
		RetryDelay: 10 * time.Second,
		WorkerFunc: func(ctx *job.TaskContext) error {
			return purge(ctx, ctx.Instance, time.Now())
		},
	})
}

func purge(ctx context.Context, inst *instance.Instance, now time.Time) error {
	remaining, err := deleteOldDocs(ctx, inst, now)
	if err == nil && remaining == 0 {
		return nil
	}
	// Nothing else schedules a purge on an instance without activity.
	return errors.Join(err, schedulePurge(inst))
}

// deleteOldDocs returns the number of documents that remain in the journal.
func deleteOldDocs(ctx context.Context, inst *instance.Instance, now time.Time) (int, error) {
	limit := formatWindow(now.Add(-retention))
	for {
		var docs []*Activity
		req := &couchdb.AllDocsRequest{EndKey: limit, Limit: purgeBatch}
		err := couchdb.GetAllDocs(inst, consts.SharingsActivity, req, &docs)
		if couchdb.IsNoDatabaseError(err) {
			return 0, nil
		}
		if err != nil {
			return 0, err
		}
		if len(docs) == 0 {
			break
		}
		olds := make([]couchdb.Doc, len(docs))
		for i, doc := range docs {
			olds[i] = doc
		}
		if err := couchdb.BulkDeleteDocs(inst, consts.SharingsActivity, olds); err != nil {
			return 0, err
		}
		if err := ctx.Err(); err != nil {
			return 0, err
		}
	}
	return couchdb.CountNormalDocs(inst, consts.SharingsActivity)
}

// schedulePurge schedules a purge when none is pending. A due trigger is not
// pending: it can be the one of the running purge, as the scheduler deletes it
// after it has pushed the job. A stale one would never fire: it is deleted.
func schedulePurge(inst *instance.Instance) error {
	sys := job.System()
	triggers, err := sys.GetAllTriggers(inst)
	if err != nil {
		return err
	}
	for _, t := range triggers {
		infos := t.Infos()
		if infos.WorkerType != WorkerPurge {
			continue
		}
		age := stalePurge
		if infos.Metadata != nil {
			age = time.Since(infos.Metadata.CreatedAt)
		}
		if age < duePurge {
			return nil
		}
		if age < stalePurge {
			continue
		}
		if err := sys.DeleteTrigger(inst, t.ID()); err != nil && !errors.Is(err, job.ErrNotFoundTrigger) {
			return err
		}
	}
	t, err := job.NewTrigger(inst, job.TriggerInfos{
		Type:       "@in",
		WorkerType: WorkerPurge,
		Arguments:  purgeDelay.String(),
	}, nil)
	if err != nil {
		return err
	}
	return sys.AddTrigger(t)
}
