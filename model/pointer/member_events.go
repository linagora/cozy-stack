package pointer

import (
	"slices"
	"time"

	"github.com/cozy/cozy-stack/model/app"
	"github.com/cozy/cozy-stack/model/instance"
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
	sharing.WriteDriveEnded = writeDriveEnded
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
	Member string `json:"member,omitempty"`
	Email  string `json:"email,omitempty"`
	// PreviousEmail is the former e-mail of a member whose e-mail changed: the
	// side service moves her row to the new one.
	PreviousEmail string `json:"previous_email,omitempty"`
	ReadOnly      bool   `json:"read_only"`
	Status        string `json:"status"`
}

// memberChanged pushes the job that publishes the change of a member of a
// shared drive: the side service gives its members the documents of the
// drive.
func memberChanged(inst *instance.Instance, s *sharing.Sharing, change sharing.MemberChange, m sharing.Member, previous string, traced, at time.Time) {
	log := inst.Logger().WithNamespace("pointer")
	// Named by neither, nobody could tell whose event it is.
	if m.Instance == "" && m.Email == "" {
		return
	}
	// The ID a trace of the change would send it again under, if the change
	// took a right away.
	id := memberEventID(s.SID, &m, change, traced)
	data := memberDataOf(inst, s, m)
	data.PreviousEmail = previous
	msg := &eventMessage{ID: id, Type: memberEventTypes[change], Time: at, Member: &data}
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
// side service may write, and a ready app of the instance declares.
func holdsPointersOfSenders(inst *instance.Instance, s *sharing.Sharing) (bool, error) {
	return newPointersGate(inst).holds(s)
}

// pointersGate reads the apps and the drives of the instance once, for the
// drives checked one after the other.
type pointersGate struct {
	inst     *instance.Instance
	declared map[string]bool
	resolver *ScopeResolver
}

func newPointersGate(inst *instance.Instance) *pointersGate {
	return &pointersGate{inst: inst, declared: map[string]bool{}}
}

func (g *pointersGate) holds(s *sharing.Sharing) (bool, error) {
	for _, sender := range config.GetConfig().PointerSenders {
		for _, mime := range sender.Mimes {
			mime, _ = vfs.ExtractMimeAndClass(mime)
			// The cheap gate first: no app of the type, no pointer to look for.
			declared, ok := g.declared[mime]
			if !ok {
				var err error
				if declared, err = anAppDeclares(g.inst, mime); err != nil {
					return false, err
				}
				g.declared[mime] = declared
			}
			if !declared {
				continue
			}
			if g.resolver == nil {
				var err error
				if g.resolver, err = NewScopeResolver(g.inst); err != nil {
					return false, err
				}
			}
			if holds, err := g.resolver.DriveHolds(s, mime); err != nil || holds {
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
// operation, for an addition to an active drive.
func driveHoldsPointers(inst *instance.Instance, s *sharing.Sharing) (bool, error) {
	if len(config.GetConfig().PointerSenders) == 0 {
		return false, nil
	}
	return holdsPointersOfSenders(inst, s)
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
