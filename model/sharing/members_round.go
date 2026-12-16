package sharing

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cozy/cozy-stack/client/request"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/couchdb/revision"
	"github.com/cozy/cozy-stack/pkg/jsonapi"
	"github.com/labstack/echo/v4"
	"golang.org/x/sync/errgroup"
)

// MembersWorker is the worker that sends the member list of a sharing to its
// recipients (ADR 018).
const MembersWorker = "share-members"

const (
	// membersWindow is how long the member list rounds of a sharing are
	// batched.
	membersWindow = 3 * time.Second
	// membersWindowTTL only frees the window of a round that is lost: the
	// round deletes it when it starts.
	membersWindowTTL = time.Minute
	// membersParallel is how many recipients a round sends the list to at a
	// time.
	membersParallel = 4
)

// MembersMessage is the message of a share-members job. Without a member, it
// is a round, for all the active recipients. With one, it is the retry of a
// failed delivery to this recipient.
type MembersMessage struct {
	SharingID   string `json:"sharing_id"`
	MemberIndex int    `json:"member_index,omitempty"`
	// OpenedAt is when the window of a round opened, in Unix milliseconds
	OpenedAt int64 `json:"opened_at,omitempty"`
}

func membersWindowKey(inst *instance.Instance, sharingID string) string {
	return "sharing-members:" + inst.DBPrefix() + ":" + sharingID
}

// NotifyRecipients asks for a round that sends the member list to the active
// recipients. The rounds of a sharing are batched in a window: only the call
// that opens it schedules the round, which sends the list of when it runs.
func (s *Sharing) NotifyRecipients(inst *instance.Instance) {
	if !s.Owner {
		return
	}
	log := inst.Logger().WithNamespace("sharing")
	c := config.GetConfig().CacheStorage
	key := membersWindowKey(inst, s.SID)
	opened, err := c.SetNX(key, []byte{'1'}, membersWindowTTL)
	if err != nil {
		log.Warnf("Cannot open a member list window for %s: %s", s.SID, err)
		return
	}
	if !opened {
		return
	}
	t, err := job.NewTrigger(inst, job.TriggerInfos{
		Type:       "@in",
		WorkerType: MembersWorker,
		Arguments:  membersWindow.String(),
	}, MembersMessage{SharingID: s.SID, OpenedAt: time.Now().UnixMilli()})
	if err == nil {
		err = job.System().AddTrigger(t)
	}
	if err != nil {
		// The next change opens a new window
		c.Clear(key)
		log.Warnf("Cannot schedule the member list of %s: %s", s.SID, err)
	}
}

// SendMembers runs a share-members job: it sends the current member list to
// the active recipients, or to the one of a retry. A failed delivery of a
// round is retried in a job pushed on the broker, for its recipient only.
func SendMembers(ctx context.Context, inst *instance.Instance, msg MembersMessage, broker job.Broker) error {
	if msg.MemberIndex == 0 {
		// Close the window before loading the sharing: a change saved after
		// this point opens a new one, so that none is missed.
		config.GetConfig().CacheStorage.Clear(membersWindowKey(inst, msg.SharingID))
	}
	s, err := FindSharing(inst, msg.SharingID)
	if couchdb.IsNotFoundError(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !s.Owner || len(s.Members) != len(s.Credentials)+1 {
		return nil
	}
	params := s.recipientsParams()
	params.Revision = revision.Generation(s.SRev)
	body, err := json.Marshal(params)
	if err != nil {
		return err
	}
	r := newMembersRound(inst, s, body)
	log := inst.Logger().WithNamespace("sharing")

	if msg.MemberIndex > 0 {
		if msg.MemberIndex >= len(s.Members) || !shouldNotifyMember(s, msg.MemberIndex) {
			return nil
		}
		retry, err := r.send(msg.MemberIndex)
		if err != nil && !retry {
			log.Infof("Member list of %s not sent to member %d: %s", s.SID, msg.MemberIndex, err)
			return nil
		}
		return err
	}

	// How long the round waited after its window, not the time it takes
	late := time.Since(time.UnixMilli(msg.OpenedAt)) - membersWindow
	var g errgroup.Group
	g.SetLimit(membersParallel)
	var recipients int
	var failed atomic.Int32
	for i := range s.Members {
		if ctx.Err() != nil {
			break
		}
		if !shouldNotifyMember(s, i) {
			continue
		}
		recipients++
		g.Go(func() error {
			retry, err := r.send(i)
			if err == nil {
				return nil
			}
			failed.Add(1)
			log.Infof("Member list of %s not sent to member %d: %s", s.SID, i, err)
			if retry {
				r.pushRetry(broker, i)
			}
			return nil
		})
	}
	_ = g.Wait()
	log.Infof("Member list round of %s: %s late, %d recipients, %d failed",
		s.SID, late.Round(time.Millisecond), recipients, failed.Load())
	return ctx.Err()
}

// membersRound sends one member list. Its deliveries run in parallel, but
// they refresh the tokens one at a time, as a refresh saves the sharing.
type membersRound struct {
	inst    *instance.Instance
	s       *Sharing
	body    []byte
	refresh sync.Mutex
	// codes are the codes of the members who have not accepted yet
	codes func() (map[string]string, error)
}

func newMembersRound(inst *instance.Instance, s *Sharing, body []byte) *membersRound {
	return &membersRound{inst: inst, s: s, body: body,
		codes: sync.OnceValues(func() (map[string]string, error) {
			perms, err := permission.GetForSharePreview(inst, s.SID)
			if couchdb.IsNotFoundError(err) {
				return nil, nil
			}
			if err != nil {
				return nil, err
			}
			return perms.Codes, nil
		}),
	}
}

// send sends the list to the member i, and tells whether a failure can be
// retried: an answer that a retry will not change cannot.
func (r *membersRound) send(i int) (bool, error) {
	s := r.s
	m := &s.Members[i]
	u, err := url.Parse(m.Instance)
	if m.Instance == "" || err != nil {
		return false, ErrInvalidURL
	}
	c := &s.Credentials[i-1]
	var token string
	if m.Status == MemberStatusReady {
		if c.AccessToken == nil {
			return false, ErrNoOAuthClient
		}
		token = c.AccessToken.AccessToken
	} else {
		codes, err := r.codes()
		if err != nil {
			return true, err
		}
		if token = codes[previewCodeKey(m, i)]; token == "" {
			return false, ErrNoOAuthClient
		}
	}
	opts := &request.Options{
		Method: http.MethodPut,
		Scheme: u.Scheme,
		Domain: u.Host,
		Path:   "/sharings/" + s.SID + "/recipients",
		Headers: request.Headers{
			echo.HeaderAccept:        jsonapi.ContentType,
			echo.HeaderContentType:   jsonapi.ContentType,
			echo.HeaderAuthorization: "Bearer " + token,
		},
		Body:       bytes.NewReader(r.body),
		ParseError: ParseRequestError,
	}
	res, err := request.Req(opts)
	if res != nil && ShouldRefreshToken(res.StatusCode) {
		r.refresh.Lock()
		res, err = RefreshToken(r.inst, res, err, s, m, c, opts, r.body)
		r.refresh.Unlock()
	}
	if err != nil {
		// A conflict on the recipient is a write that collided, not a refusal
		return res == nil || res.StatusCode/100 != 4 || res.StatusCode == http.StatusConflict, err
	}
	res.Body.Close()
	return false, nil
}

// pushRetry pushes a job that sends the current list to the member i only.
func (r *membersRound) pushRetry(broker job.Broker, i int) {
	msg, err := job.NewMessage(MembersMessage{SharingID: r.s.SID, MemberIndex: i})
	if err == nil {
		_, err = broker.PushJob(r.inst, &job.JobRequest{WorkerType: MembersWorker, Message: msg})
	}
	if err != nil {
		r.inst.Logger().WithNamespace("sharing").
			Warnf("Cannot retry the member list of %s for member %d: %s", r.s.SID, i, err)
	}
}

// shouldNotifyMember tells whether the member i is a recipient that receives
// the member list.
func shouldNotifyMember(s *Sharing, i int) bool {
	if i == 0 { // Don't notify the owner
		return false
	}
	m := s.Members[i]
	if m.Status == MemberStatusReady {
		return true
	}
	if m.Status != MemberStatusPendingInvitation && m.Status != MemberStatusSeen {
		return false
	}
	return m.Instance != ""
}
