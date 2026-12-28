package pointer

import (
	"slices"
	"time"

	"github.com/cozy/cozy-stack/model/app"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
)

var memberEventTypes = map[sharing.MemberChange]string{
	sharing.MemberAdded:   rabbitmq.RoutingKeyDriveMemberAdded,
	sharing.MemberUpdated: rabbitmq.RoutingKeyDriveMemberUpdated,
	sharing.MemberRemoved: rabbitmq.RoutingKeyDriveMemberRemoved,
}

func init() {
	sharing.OnDriveMemberChange = memberChanged
	sharing.DriveHoldsPointers = driveHoldsPointers
}

// memberData is the data of a com.twake.drive.sharing.member event, as the
// side service of Docs reads it.
type memberData struct {
	SharingID string `json:"sharing_id"`
	Instance  string `json:"instance"`
	Owner     bool   `json:"owner"`
	Drive     bool   `json:"drive"`
	// Member is the URL of the instance of the member, absent before she
	// accepts.
	Member   string `json:"member,omitempty"`
	Email    string `json:"email,omitempty"`
	ReadOnly bool   `json:"read_only"`
	Status   string `json:"status"`
}

// memberChanged pushes the job that publishes the change of a member of a
// shared drive that holds a pointer of a side service: the service gives its
// members the documents of the drive.
func memberChanged(inst *instance.Instance, s *sharing.Sharing, change sharing.MemberChange, m sharing.Member, at time.Time) {
	log := inst.Logger().WithNamespace("pointer")
	// Named by neither, nobody could tell whose event it is.
	if m.Instance == "" && m.Email == "" {
		return
	}
	// The ID a trace of the change would send it again under, if the change
	// took a right away.
	id := memberEventID(s.SID, sharing.DriveMemberKey(&m), string(change), at)
	data := memberDataOf(inst, s, m)
	msg := &eventMessage{ID: id, Type: memberEventTypes[change], Time: at, Member: &data, Trace: lossTraceID(id)}
	raw, err := job.NewMessage(msg)
	if err == nil {
		_, err = job.System().PushJob(inst, &job.JobRequest{WorkerType: WorkerEvents, Message: raw})
	}
	if err != nil {
		// The member stays out of the logs: only the drive is named.
		log.Errorf("Cannot push the %s event of drive %s: %s", change, s.SID, err)
	}
}

func memberDataOf(inst *instance.Instance, s *sharing.Sharing, m sharing.Member) memberData {
	return memberData{
		SharingID: s.SID, Instance: inst.Domain, Owner: s.Owner, Drive: s.Drive,
		Member: m.Instance, Email: m.Email, ReadOnly: m.ReadOnly, Status: m.Status,
	}
}

// holdsPointersOfSenders tells if the drive holds a pointer of a mime type a
// side service may write, and a ready app of the instance declares. A drive
// being removed, no longer active, is counted too. For a removal, the app may
// be gone: the side service still gave the member the documents.
func holdsPointersOfSenders(inst *instance.Instance, s *sharing.Sharing, removal bool) (bool, error) {
	var resolver *ScopeResolver
	for _, sender := range config.GetConfig().PointerSenders {
		for _, mime := range sender.Mimes {
			mime, _ = vfs.ExtractMimeAndClass(mime)
			// The cheap gate first: no app of the type, no pointer to look for.
			if !removal {
				declared, err := anAppDeclares(inst, mime)
				if err != nil {
					return false, err
				}
				if !declared {
					continue
				}
			}
			if resolver == nil {
				var err error
				if resolver, err = NewScopeResolver(inst); err != nil {
					return false, err
				}
				resolver.roots.IncludeDrive(s)
			}
			if holds, err := resolver.DriveHolds(s, mime); err != nil || holds {
				return holds, err
			}
		}
	}
	return false, nil
}

// anAppDeclares tells if a webapp of the instance declares the pointers of
// the mime type, whatever its state.
func anAppDeclares(inst *instance.Instance, mime string) (bool, error) {
	apps, err := app.ListWebappsForIntents(inst)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(apps, func(a *app.WebappManifest) bool { return a.DeclaresPointers(mime) }), nil
}

// driveHoldsPointers is read by the sharing in the request, once per
// operation, while the drive is still there.
func driveHoldsPointers(inst *instance.Instance, s *sharing.Sharing, removal bool) (bool, error) {
	if len(config.GetConfig().PointerSenders) == 0 {
		return false, nil
	}
	// The revocation on trash gives an instance made of the prefix and the
	// domain only: the VFS needs the whole one, never a partial one.
	full, err := lifecycle.GetInstance(inst.Domain)
	if err != nil {
		return false, err
	}
	return holdsPointersOfSenders(full, s, removal)
}

func memberRequest(inst *instance.Instance, msg *eventMessage) rabbitmq.PublishRequest {
	return rabbitmq.ActivityRequest(inst.ContextName, rabbitmq.CloudEvent{
		ID:       msg.ID,
		Type:     msg.Type,
		Time:     msg.Time,
		TwakeOrg: inst.OrgID,
		Data:     msg.Member,
	})
}
