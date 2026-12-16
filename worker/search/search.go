// Package search registers the workers that index the files for the
// server-side file search.
package search

import (
	"runtime"
	"time"

	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/search"
	"github.com/cozy/cozy-stack/model/search/purge"
)

func init() {
	job.AddWorker(&job.WorkerConfig{
		WorkerType:   search.WorkerType,
		Reserved:     true,
		Concurrency:  runtime.NumCPU(),
		MaxExecCount: 3,
		RetryDelay:   30 * time.Second,
		Timeout:      15 * time.Minute,
		WorkerFunc: func(ctx *job.TaskContext) error {
			return search.Index(ctx, ctx.Instance, ctx.Logger())
		},
	})
	job.AddWorker(&job.WorkerConfig{
		WorkerType:   search.ContentWorkerType,
		Reserved:     true,
		Concurrency:  runtime.NumCPU(),
		MaxExecCount: 3,
		RetryDelay:   time.Minute,
		// Up to 500 files, and Ghostscript has 30 s for a PDF. The purge of a
		// destroyed instance runs again after it.
		Timeout: purge.ContentTimeout,
		WorkerFunc: func(ctx *job.TaskContext) error {
			var msg search.ContentMessage
			if err := ctx.UnmarshalMessage(&msg); err != nil {
				return err
			}
			return search.IndexContent(ctx, ctx.Instance, msg.IDs, ctx.Logger())
		},
	})
	job.AddWorker(&job.WorkerConfig{
		WorkerType: purge.WorkerType,
		Reserved:   true,
		// A job only starts two OpenSearch tasks, but its retries wait in
		// the worker
		Concurrency:  runtime.NumCPU(),
		MaxExecCount: 3,
		RetryDelay:   time.Minute,
		Timeout:      time.Minute,
		WorkerFunc: func(ctx *job.TaskContext) error {
			var msg purge.Message
			if err := ctx.UnmarshalMessage(&msg); err != nil {
				return err
			}
			return purge.CleanInstance(ctx, msg.Domain, msg.OwnerUID)
		},
	})
}
