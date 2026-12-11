package driveusage

import (
	"context"
	"fmt"
	"runtime"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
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
		WorkerFunc: func(ctx *job.TaskContext) error {
			return report(ctx, ctx.Publisher, ctx.Instance)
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
