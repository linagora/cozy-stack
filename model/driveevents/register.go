package driveevents

import (
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/model/vfs"
)

func init() {
	if !testing.Testing() {
		return
	}
	registerDirWorker()
	job.AddWorker(&job.WorkerConfig{
		WorkerType:  WorkerType,
		Concurrency: 1,
		// 5 s, 10 s, 20 s... : the last try comes about 40 minutes after the
		// first one, long enough to outlast a restart of RabbitMQ.
		MaxExecCount: 10,
		RetryDelay:   5 * time.Second,
		Reserved:     true,
		Timeout:      time.Minute,
		WorkerFunc:   work,
	})
	vfs.FileChanged = fileChanged
	vfs.DirChanged = dirChanged
	permission.LinkChanged = linkChanged
}
