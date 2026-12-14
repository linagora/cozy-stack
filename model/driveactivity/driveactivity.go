// Package driveactivity counts the files the members create, update and
// delete in the shared drives that report their activity, and publishes the
// counts on the activity exchange once per window, member and top folder.
package driveactivity

import (
	"strconv"
	"time"

	"github.com/cozy/cozy-stack/model/driveactivity/window"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
)

// Count records a change made by member in the drive s. The change itself is
// already done, so the digest is best effort: Count only logs its errors.
func Count(inst *instance.Instance, s *sharing.Sharing, member *sharing.Member, kind string, file *vfs.FileDoc) {
	if file == nil || member == nil || member.Email == "" || !s.ReportsActivity() {
		return
	}
	st, ok := getStore()
	if !ok {
		return
	}
	delay := window.Of(inst)
	start := strconv.FormatInt(time.Now().UnixMilli(), 10)
	c := change{member: member.Email, folder: file.DirID, kind: kind, name: file.DocName}
	start, opened, err := st.add(driveKey(inst, s.SID), c, start, delay)
	if err != nil {
		inst.Logger().WithNamespace("drive-activity").
			Warnf("Cannot count a change in drive %s: %s", s.SID, err)
		return
	}
	if !opened {
		return
	}
	if err := scheduleFlush(inst, s.SID, start, delay); err != nil {
		inst.Logger().WithNamespace("drive-activity").
			Warnf("Cannot schedule the flush of drive %s: %s", s.SID, err)
	}
}

func scheduleFlush(inst *instance.Instance, sharingID, start string, window time.Duration) error {
	msg, err := job.NewMessage(&FlushMessage{SharingID: sharingID, Window: start})
	if err != nil {
		return err
	}
	t, err := job.NewTrigger(inst, job.TriggerInfos{
		Type:       "@in",
		WorkerType: WorkerFlush,
		Arguments:  window.String(),
	}, msg)
	if err != nil {
		return err
	}
	return job.System().AddTrigger(t)
}

func driveKey(inst *instance.Instance, sharingID string) string {
	return inst.DBPrefix() + "/" + sharingID
}
