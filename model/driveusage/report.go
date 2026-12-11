package driveusage

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/messaging"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
)

// WorkerReport publishes the drive usage of an instance.
const WorkerReport = "drive-usage"

func init() {
	job.AddWorker(&job.WorkerConfig{
		WorkerType:   WorkerReport,
		Concurrency:  runtime.NumCPU(),
		MaxExecCount: 5,
		Reserved:     true,
		Timeout:      5 * time.Minute,
		// 10, 20, 40 and 80 s, enough for a broker restart: the wait holds a
		// worker slot, so not longer.
		RetryDelay: 10 * time.Second,
		// Unroutable until Twake Quota binds its queue: a retry cannot help.
		ErrorHook: func(err error) bool { return !errors.Is(err, rabbitmq.ErrPublishReturned) },
		WorkerFunc: func(ctx *job.TaskContext) error {
			// Brings the views up to date, as a request does, for an
			// instance not opened since they changed.
			inst, err := lifecycle.GetInstance(ctx.Instance.Domain)
			if err != nil {
				return err
			}
			return report(ctx, ctx.Publisher, inst)
		},
	})
}

// report publishes the usage of an instance of an organization, as GET
// /settings/disk-usage counts it, with the part of it in the trash and in old
// versions.
func report(ctx context.Context, pub messaging.Publisher, inst *instance.Instance) error {
	if inst.OrgID == "" || !settingsOf(inst).enabled {
		return nil
	}
	// Closed before the reads, so a change made during them opens a new window.
	if cli := config.GetConfig().SessionStorage; cli != nil {
		cli.Del(ctx, windowKey(inst))
	}
	account := rabbitmq.QuotaAccount{WorkplaceFqdn: inst.Domain}
	if inst.IsOrganizationInstance() {
		account = rabbitmq.QuotaAccount{OrganizationID: inst.OrgID}
	}

	// Taken before the reads, so the usage is never older than its time.
	measuredAt := time.Now().UTC()
	fs := inst.VFS()
	trash, err := fs.TrashUsage()
	if err != nil {
		return fmt.Errorf("trash usage: %w", err)
	}
	versions, err := fs.VersionsUsage()
	if err != nil {
		return fmt.Errorf("versions usage: %w", err)
	}
	files, err := fs.FilesUsage()
	if err != nil {
		return fmt.Errorf("files usage: %w", err)
	}
	used := files + versions

	return pub.Publish(ctx, rabbitmq.PublishRequest{
		ContextName: inst.ContextName,
		Exchange:    rabbitmq.ExchangeQuota,
		RoutingKey:  rabbitmq.RoutingKeyStorageUsageReported,
		Payload: rabbitmq.StorageUsageReportedMessage{
			App:       "drive",
			Account:   account,
			UsedBytes: used,
			// The trash is read apart from the files, so a file destroyed in
			// between could make it outgrow them: Twake Quota refuses that.
			TrashAndVersionsBytes: min(trash+versions, used),
			MeasuredAt:            measuredAt,
		},
	})
}
