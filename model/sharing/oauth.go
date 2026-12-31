package sharing

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/cozy/cozy-stack/client/auth"
	"github.com/cozy/cozy-stack/client/request"
	"github.com/cozy/cozy-stack/model/bitwarden/settings"
	"github.com/cozy/cozy-stack/model/contact"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/oauth"
	"github.com/cozy/cozy-stack/model/permission"
	csettings "github.com/cozy/cozy-stack/model/settings"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/jsonapi"
	"github.com/cozy/cozy-stack/pkg/lock"
	"github.com/cozy/cozy-stack/pkg/safehttp"
	jwt "github.com/golang-jwt/jwt/v5"
	"github.com/labstack/echo/v4"
)

const InteractiveSharingQueryParam = "interactive"

// CreateSharingRequest sends information about the sharing to the recipient's
// cozy. For a drive, driveToken is the recipient's share-interact code, or
// empty to look it up.
func (m *Member) CreateSharingRequest(inst *instance.Instance, s *Sharing, c *Credentials, u *url.URL, driveToken string) error {
	invitation, err := s.invitation(inst, c, driveToken)
	if err != nil {
		return err
	}
	invitation.NbFiles = s.countFiles(inst)
	var creds *interface{}
	if invitation.Credentials != nil {
		var list interface{} = invitation.Credentials
		creds = &list
	}
	sh := APISharing{invitation, creds, nil}
	data, err := jsonapi.MarshalObject(&sh)
	if err != nil {
		return err
	}
	body, err := json.Marshal(jsonapi.Document{Data: &data})
	if err != nil {
		return err
	}
	opts := request.Options{
		Method: http.MethodPut,
		Scheme: u.Scheme,
		Domain: u.Host,
		Path:   "/sharings/" + s.SID,
		Headers: request.Headers{
			echo.HeaderAccept:      jsonapi.ContentType,
			echo.HeaderContentType: jsonapi.ContentType,
		},
		Queries: u.Query(),
		Body:    bytes.NewReader(body),
	}
	res, err := request.Req(&opts)
	if res != nil && res.StatusCode == http.StatusConflict {
		return ErrAlreadyAccepted
	}
	if err != nil {
		return err
	}
	res.Body.Close()
	return nil
}

// invitation returns the sharing as the recipient with these credentials
// receives it, without its number of files: the instances of the other members
// are private. For a drive, driveToken is the recipient's share-interact code,
// or empty to look it up.
func (s *Sharing) invitation(inst *instance.Instance, c *Credentials, driveToken string) (*Sharing, error) {
	if len(c.XorKey) == 0 {
		return nil, ErrInvalidSharing
	}

	rules := s.Rules
	if !s.Drive {
		rules = make([]Rule, 0, len(s.Rules))
		for _, rule := range s.Rules {
			if rule.Local {
				continue
			}
			if rule.FilesByID() && len(rule.Values) > 0 {
				if fileDoc, err := inst.VFS().FileByID(rule.Values[0]); err == nil {
					// err != nil means that the target is a directory and not
					// a file, and we leave the mime blank in that case.
					rule.Mime = fileDoc.Mime
				}
			}
			values := make([]string, len(rule.Values))
			for i, v := range rule.Values {
				switch rule.Selector {
				case "", "id", "_id", "organization_id":
					values[i] = XorID(v, c.XorKey)
				case couchdb.SelectorReferencedBy:
					parts := strings.SplitN(v, "/", 2)
					values[i] = parts[0] + "/" + XorID(parts[1], c.XorKey)
				default:
					values[i] = v
				}
			}
			rule.Values = values
			rules = append(rules, rule)
		}
	}

	var memberIndex int
	members := make([]Member, len(s.Members))
	for i, m := range s.Members {
		// Instance and name are private...
		members[i] = Member{
			Status:       m.Status,
			PublicName:   m.PublicName,
			Email:        m.Email,
			ReadOnly:     m.ReadOnly,
			OnlyInGroups: m.OnlyInGroups,
			Groups:       m.Groups,
		}
		// ... except for the sharer and the recipient of this request
		if i == 0 || &s.Credentials[i-1] == c {
			memberIndex = i
			members[i].Instance = m.Instance
		}
	}

	// The request invites its recipient.
	if memberIndex > 0 && members[memberIndex].Status == MemberStatusMailNotSent {
		members[memberIndex].Status = MemberStatusPendingInvitation
	}

	var creds []Credentials
	if s.Drive {
		token := driveToken
		if token == "" {
			var err error
			if token, err = s.GetInteractCode(inst, &s.Members[memberIndex], memberIndex); err != nil {
				return nil, err
			}
		}
		creds = []Credentials{{
			DriveToken: token,
			State:      c.State,
		}}
	}

	return &Sharing{
		SID:           s.SID,
		Drive:         s.Drive,
		DriveRootType: s.DriveRootType,
		OrgDrive:      s.OrgDrive,
		Active:        false,
		Owner:         false,
		Open:          s.Open,
		AccessMode:    s.AccessMode,
		Description:   s.Description,
		AppSlug:       s.AppSlug,
		PreviewPath:   s.PreviewPath,
		CreatedAt:     s.CreatedAt,
		UpdatedAt:     s.UpdatedAt,
		Rules:         rules,
		Members:       members,
		Groups:        s.Groups,
		Credentials:   creds,
	}, nil
}

// countFiles returns the number of files that should be uploaded on the
// initial synchronisation.
func (s *Sharing) countFiles(inst *instance.Instance) int {
	count := 0
	for _, rule := range s.Rules {
		if rule.DocType != consts.Files || rule.Local || len(rule.Values) == 0 {
			continue
		}

		if rule.Selector == "" || rule.Selector == "id" {
			fs := inst.VFS()
			for _, fileID := range rule.Values {
				dir, _, err := fs.DirOrFileByID(fileID)
				if err != nil {
					continue
				}
				if dir != nil {
					_, nb, err := fs.DirSize(dir)
					if err != nil {
						continue
					}
					count += int(nb)
				} else {
					count++
				}
			}
		} else {
			var resCount couchdb.ViewResponse
			for _, val := range rule.Values {
				reqCount := &couchdb.ViewRequest{Key: val, Reduce: true}
				err := couchdb.ExecView(inst, couchdb.FilesReferencedByView, reqCount, &resCount)
				if err == nil && len(resCount.Rows) > 0 {
					count += int(resCount.Rows[0].Value.(float64))
				}
			}
		}
	}
	return count
}

// RegisterCozyURL saves a new Cozy URL for a member
func (s *Sharing) RegisterCozyURL(inst *instance.Instance, m *Member, cozyURL string) error {
	return s.registerCozyURL(inst, m, cozyURL, false)
}

// RegisterCozyURLInteractive saves a Cozy URL discovered during an interactive
// acceptance flow and marks the recipient request so auto-accept is skipped.
func (s *Sharing) RegisterCozyURLInteractive(inst *instance.Instance, m *Member, cozyURL string) error {
	return s.registerCozyURL(inst, m, cozyURL, true)
}

func (s *Sharing) registerCozyURL(inst *instance.Instance, m *Member, cozyURL string, interactive bool) error {
	if !s.Owner {
		return ErrInvalidSharing
	}
	if m.Status == MemberStatusReady {
		return ErrAlreadyAccepted
	}
	if m.Status == MemberStatusOwner || m.Status == MemberStatusRevoked {
		return ErrMemberNotFound
	}

	cozyURL = strings.TrimSpace(cozyURL)
	if !strings.Contains(cozyURL, "://") {
		cozyURL = "https://" + cozyURL
	}
	u, err := url.Parse(cozyURL)
	if err != nil || u.Host == "" {
		return ErrInvalidURL
	}
	u.Path = ""
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	before := *m
	m.Instance = u.String()
	if interactive {
		q := u.Query()
		q.Set(InteractiveSharingQueryParam, "true")
		u.RawQuery = q.Encode()
	}

	creds := s.FindCredentials(m)
	if creds == nil {
		return ErrInvalidSharing
	}
	if err = m.CreateSharingRequest(inst, s, creds, u, ""); err != nil {
		inst.Logger().WithNamespace("sharing").Warnf("Error on sharing request: %s", err)
		if errors.Is(err, ErrAlreadyAccepted) {
			return err
		}
		return ErrRequestFailed
	}
	creds.BatchPending = false // the member accepts by hand, not the batch
	// Another member's setup can save triggers mid-request. Don't send the invitation twice.
	var invitationChanged bool
	err = updateSharingWithConflictRetry(inst, s, 3, func(latest *Sharing) bool {
		current, currentCreds, lookupErr := latest.memberAndCredentialsByState(creds.State)
		invitationChanged = lookupErr != nil || creds.State == "" ||
			len(latest.Members) != len(latest.Credentials)+1 ||
			!current.Same(before) || current.Status != before.Status || current.ReadOnly != before.ReadOnly
		if invitationChanged {
			return true
		}
		if current.Instance == m.Instance && !currentCreds.BatchPending {
			return true
		}
		current.Instance = m.Instance
		currentCreds.BatchPending = false
		return false
	})
	if invitationChanged {
		return ErrInvalidSharing
	}
	return err
}

// GenerateOAuthURL takes care of creating a correct OAuth request for
// the given member of the sharing.
func (m *Member) GenerateOAuthURL(s *Sharing, shortcut string) (string, error) {
	if !s.Owner || len(s.Members) != len(s.Credentials)+1 {
		return "", ErrInvalidSharing
	}
	creds := s.FindCredentials(m)
	if creds == nil {
		return "", ErrInvalidSharing
	}
	if m.Instance == "" {
		return "", ErrNoOAuthClient
	}

	u, err := url.Parse(m.Instance)
	if err != nil {
		return "", err
	}
	u.Path = "/auth/authorize/sharing"

	q := url.Values{
		"sharing_id": {s.SID},
		"state":      {creds.State},
	}
	if shortcut != "" {
		q.Add("shortcut", shortcut)
	}
	u.RawQuery = q.Encode()

	return u.String(), nil
}

// CreateOAuthClient creates an OAuth client for a recipient of the given sharing
func CreateOAuthClient(inst *instance.Instance, m *Member) (*oauth.Client, error) {
	if m.Instance == "" {
		return nil, ErrInvalidURL
	}
	cli := oauth.Client{
		RedirectURIs: []string{m.Instance + "/sharings/answer"},
		ClientName:   "Sharing " + m.PublicName,
		ClientKind:   "sharing",
		SoftwareID:   "github.com/cozy/cozy-stack",
		ClientURI:    m.Instance + "/",
	}
	if err := cli.Create(inst, oauth.NotPending); err != nil {
		return nil, ErrInternalServerError
	}
	return &cli, nil
}

// DeleteOAuthClient removes the client associated to the given member, and the
// previous ones that could not be deleted before. All are tried: those that
// remain stay on the credentials, and the first error is returned.
func DeleteOAuthClient(inst *instance.Instance, m *Member, cred *Credentials) error {
	if m.Instance == "" {
		return ErrInvalidURL
	}
	// The current client first: it is the one that gives the member access.
	firstErr := deleteClient(inst, cred.InboundClientID)
	var remaining []string
	for _, clientID := range cred.PreviousInboundClientIDs {
		if err := deleteClient(inst, clientID); err != nil {
			remaining = append(remaining, clientID)
			firstErr = cmp.Or(firstErr, err)
		}
	}
	cred.PreviousInboundClientIDs = remaining
	return firstErr
}

// deletePreviousClients deletes the clients that the answers of the member i+1
// replaced. An ID stays on the credentials until its client is gone, so that
// the next answer or a revocation deletes it.
func (s *Sharing) deletePreviousClients(inst *instance.Instance, i int) {
	log := inst.Logger().WithNamespace("sharing")
	var gone []string
	for _, clientID := range s.Credentials[i].PreviousInboundClientIDs {
		if err := deleteClient(inst, clientID); err != nil {
			log.Warnf("Cannot delete the previous client of the member: %s", err)
			continue
		}
		gone = append(gone, clientID)
	}
	if len(gone) == 0 {
		return
	}
	forget := func(latest *Sharing) bool {
		if i >= len(latest.Credentials) {
			return true
		}
		latest.Credentials[i].PreviousInboundClientIDs = slices.DeleteFunc(
			slices.Clone(latest.Credentials[i].PreviousInboundClientIDs),
			func(id string) bool { return slices.Contains(gone, id) })
		return false
	}
	forget(s)
	if err := updateSharingWithConflictRetry(inst, s, 3, forget); err != nil {
		log.Warnf("Cannot forget the previous clients of the member: %s", err)
	}
}

// deleteClient is replaced by the tests.
var deleteClient = deleteClientByID

func deleteClientByID(inst *instance.Instance, clientID string) error {
	if clientID == "" {
		return nil
	}
	// The same lock as for a refresh of the token, which updates the client
	unlock, err := oauth.LockClient(inst, clientID)
	if err != nil {
		return err
	}
	defer unlock()
	client, err := oauth.FindClient(inst, clientID)
	if err != nil {
		if couchdb.IsNotFoundError(err) {
			return nil
		}
		return err
	}
	if cerr := client.Delete(inst); cerr != nil {
		return errors.New(cerr.Error)
	}
	return nil
}

// ConvertOAuthClient converts an OAuth client from one type
// (model/oauth.Client) to another (client/auth.Client)
func ConvertOAuthClient(c *oauth.Client) *auth.Client {
	return &auth.Client{
		ClientID:          c.ClientID,
		ClientSecret:      c.ClientSecret,
		SecretExpiresAt:   c.SecretExpiresAt,
		RegistrationToken: c.RegistrationToken,
		RedirectURIs:      c.RedirectURIs,
		ClientName:        c.ClientName,
		ClientKind:        c.ClientKind,
		ClientURI:         c.ClientURI,
		LogoURI:           c.LogoURI,
		PolicyURI:         c.PolicyURI,
		SoftwareID:        c.SoftwareID,
		SoftwareVersion:   c.SoftwareVersion,
	}
}

// CreateAccessToken creates an access token for the given OAuth client,
// with a scope on this sharing.
func CreateAccessToken(inst *instance.Instance, cli *oauth.Client, sharingID string, verb permission.VerbSet) (*auth.AccessToken, error) {
	// The sharing ID comes from the sharer on a recipient, and it is written
	// in the scope: a separator of the scope would add rules or values to it.
	if strings.ContainsAny(sharingID, " :,") {
		return nil, ErrInvalidSharing
	}
	scope := consts.Sharings + ":" + verb.String() + ":" + sharingID
	cli.CouchID = cli.ClientID // XXX CouchID is required by CreateJWT
	refresh, err := cli.CreateJWT(inst, consts.RefreshTokenAudience, scope)
	if err != nil {
		return nil, err
	}
	access, err := cli.CreateJWT(inst, consts.AccessTokenAudience, scope)
	if err != nil {
		return nil, err
	}
	return &auth.AccessToken{
		TokenType:    "bearer",
		AccessToken:  access,
		RefreshToken: refresh,
		Scope:        scope,
	}, nil
}

// updateSharingWithConflictRetry persists the sharing and resolves stale-revision
// conflicts by reconciling the desired changes onto the latest revision.
// reconcile can mutate latest for the next retry and should return true when the
// latest revision already contains a usable final state and no write is needed.
func updateSharingWithConflictRetry(
	inst *instance.Instance,
	s *Sharing,
	retries int,
	reconcile func(latest *Sharing) bool,
) error {
	log := inst.Logger().WithNamespace("sharing")
	current := s
	for attempt := 0; ; attempt++ {
		err := couchdb.UpdateDoc(inst, current)
		if err == nil {
			*s = *current
			return nil
		}
		if !couchdb.IsConflictError(err) {
			return err
		}

		latest, findErr := FindSharing(inst, s.SID)
		if findErr != nil {
			return err
		}
		if reconcile(latest) {
			*s = *latest
			return nil
		}
		if attempt >= retries {
			return err
		}
		log.Debugf("Conflict while updating sharing %s, retrying with latest revision (%d/%d)", s.SID, attempt+1, retries)
		current = latest
	}
}

// lockAcceptance serializes the acceptances of the sharing and reloads it
// under the lock: two concurrent answers would leave different credentials on
// the owner and the recipient. The returned function releases the lock.
func (s *Sharing) lockAcceptance(inst *instance.Instance) (func(), error) {
	mu := config.Lock().ReadWrite(inst, "sharings/"+s.SID+"/accept")
	if err := mu.Lock(); err != nil {
		return nil, err
	}
	latest, err := FindSharing(inst, s.SID)
	if err != nil {
		mu.Unlock()
		return nil, err
	}
	*s = *latest
	return mu.Unlock, nil
}

// Accept sends the answer to the owner, unless the sharing is already active.
func (s *Sharing) Accept(inst *instance.Instance, state string) error {
	unlock, err := s.lockAcceptance(inst)
	if err != nil {
		return err
	}
	defer unlock()

	return s.sendAnswerIfInactive(inst, state)
}

// sendAnswerIfInactive sends the answer unless the sharing is already active.
// It must be called under lockAcceptance.
func (s *Sharing) sendAnswerIfInactive(inst *instance.Instance, state string) error {
	if s.Active {
		return nil
	}
	if err := s.sendAnswer(inst, state); err != nil && !errors.Is(err, ErrAlreadyAccepted) {
		return err
	}
	return nil
}

// sendAnswer says to the sharer's Cozy that the sharing has been accepted, and
// materialize that by an exchange of credentials. It must be called under
// lockAcceptance.
func (s *Sharing) sendAnswer(inst *instance.Instance, state string) error {
	if s.Owner || len(s.Members) < 2 || len(s.Credentials) != 1 {
		return ErrInvalidSharing
	}
	u, err := url.Parse(s.Members[0].Instance)
	if s.Members[0].Instance == "" || err != nil {
		return ErrInvalidSharing
	}
	ac, err := s.prepareAnswer(inst, state)
	if err != nil {
		return err
	}
	data, err := jsonapi.MarshalObject(ac)
	if err != nil {
		return err
	}
	body, err := json.Marshal(jsonapi.Document{Data: &data})
	if err != nil {
		return err
	}
	res, err := request.Req(&request.Options{
		Method: http.MethodPost,
		Scheme: u.Scheme,
		Domain: u.Host,
		Path:   "/sharings/" + s.SID + "/answer",
		Headers: request.Headers{
			echo.HeaderAccept:      jsonapi.ContentType,
			echo.HeaderContentType: jsonapi.ContentType,
		},
		Body: bytes.NewReader(body),
	})
	if err != nil {
		// A refused answer is not saved by the owner, and the next try makes
		// another client. Any other failure may follow a save.
		if res != nil && res.StatusCode == http.StatusConflict {
			refused := &Credentials{InboundClientID: ac.Client.ClientID}
			if err := DeleteOAuthClient(inst, &s.Members[0], refused); err != nil {
				inst.Logger().WithNamespace("sharing").
					Warnf("Cannot delete the client of a refused answer: %s", err)
			}
		}
		return fmt.Errorf("%w: %w", ErrRequestFailed, err)
	}
	defer res.Body.Close()
	var creds Credentials
	if _, err = jsonapi.BindResponse(res.Body, &creds); err != nil {
		return ErrRequestFailed
	}
	return s.saveResponse(inst, ac.Client.ClientID, &creds)
}

// prepareAnswer creates on the recipient the client and the token that the
// owner will use, and returns the answer that carries them.
func (s *Sharing) prepareAnswer(inst *instance.Instance, state string) (*APICredentials, error) {
	cli, err := CreateOAuthClient(inst, &s.Members[0])
	if err != nil {
		return nil, err
	}
	token, err := CreateAccessToken(inst, cli, s.SID, permission.ALL)
	if err != nil {
		return nil, err
	}
	name, err := csettings.PublicName(inst)
	if err != nil {
		inst.Logger().WithNamespace("sharing").
			Infof("No name for instance %v", inst)
	}
	ac := APICredentials{
		Credentials: &Credentials{
			State:       state,
			Client:      ConvertOAuthClient(cli),
			AccessToken: token,
		},
		PublicName: name,
		CID:        s.SID,
	}
	if s.FirstBitwardenOrganizationRule() != nil {
		setting, err := settings.Get(inst)
		if err != nil {
			return nil, err
		}
		ac.Bitwarden = &APIBitwarden{
			UserID:    inst.ID(),
			PublicKey: setting.PublicKey,
		}
	}
	return &ac, nil
}

// saveResponse saves on the recipient the credentials returned by the owner
// for an answer made with the client inboundClientID.
func (s *Sharing) saveResponse(inst *instance.Instance, inboundClientID string, creds *Credentials) error {
	for i, m := range s.Members {
		if i > 0 && m.Instance != "" {
			if m.Status == MemberStatusMailNotSent ||
				m.Status == MemberStatusPendingInvitation ||
				m.Status == MemberStatusSeen {
				s.Members[i].Status = MemberStatusReady
			}
		}
	}

	if err := s.SetupReceiver(inst); err != nil {
		return err
	}

	s.Credentials[0].XorKey = creds.XorKey
	s.Credentials[0].InboundClientID = inboundClientID
	s.Credentials[0].AccessToken = creds.AccessToken
	s.Credentials[0].Client = creds.Client
	s.Active = true
	s.Initial = s.NbFiles > 0

	if len(s.Members) > 0 {
		markSenderContactTrusted(inst, &s.Members[0])
	}

	return updateSharingWithConflictRetry(inst, s, 1, func(latest *Sharing) bool {
		if latest.Active {
			return true
		}
		latest.Members = s.Members
		latest.Credentials = s.Credentials
		latest.Active = s.Active
		latest.Initial = s.Initial
		if s.ShortcutID != "" {
			latest.ShortcutID = s.ShortcutID
		}
		return false
	})
}

// markSenderContactTrusted trusts the sender's contact, except for members of
// the same organization, who need no contact.
func markSenderContactTrusted(inst *instance.Instance, sender *Member) {
	options := config.GetSharingConfig(inst.ContextName)
	if !options.AutoAcceptTrustedContacts || sender == nil || sender.Email == "" || isSameOrganizationMember(inst, sender) {
		return
	}

	c, err := contact.FindByEmail(inst, sender.Email)
	if err != nil {
		// Contact doesn't exist, create it using the standardized method
		c, err = contact.Create(inst, contact.CreateOptions{
			Email:   sender.Email,
			Name:    sender.Name,
			CozyURL: sender.Instance,
		})
		if err != nil {
			if couchdb.IsConflictError(err) {
				c, err = contact.FindByEmail(inst, sender.Email)
				if err != nil {
					inst.Logger().WithNamespace("sharing").
						Debugf("Contact creation conflict and retry failed: %s", err)
					c = nil
				}
			} else {
				inst.Logger().WithNamespace("sharing").
					Warnf("Could not create contact for sender: %s", err)
			}
		} else {
			inst.Logger().WithNamespace("sharing").
				Infof("Created contact for sender %s", sender.Email)
		}
	}

	if c != nil && !c.TrustsInstance(sender.Instance) {
		if err := c.MarkAsTrusted(inst, sender.Instance); err != nil {
			inst.Logger().WithNamespace("sharing").
				Warnf("Could not mark contact as trusted: %s", err)
		} else {
			inst.Logger().WithNamespace("sharing").
				Infof("Marked contact %s as trusted after accepting sharing", sender.Email)
		}
	}
}

// checkIssuedByMember checks that the credentials of an answer come from the
// known instance of the member: this instance must accept to refresh their
// token.
func (s *Sharing) checkIssuedByMember(m *Member, creds *APICredentials) error {
	token, err := m.refreshToken(creds.Client, creds.AccessToken)
	var refused *auth.Error
	if errors.As(err, &refused) && refused.Value != "" {
		return ErrAlreadyAccepted
	}
	if err != nil {
		return fmt.Errorf("%w: %w", ErrRequestFailed, err)
	}
	if token.Scope != consts.Sharings+":"+permission.ALL.String()+":"+s.SID {
		return ErrAlreadyAccepted
	}
	return nil
}

// answerDeadline is how long after the arrival of an answer the owner can still
// start to save it: the member gives up after 10s (safehttp.DefaultClient), and
// must get the 503 before that.
var answerDeadline = 8 * time.Second

// ownerAnswersLock serializes, on the owner's side of any sharing, the saves
// made while the members accept all at once. With Redis, Lock waits 20s at
// most, then returns lock.ErrTooManyRetries, a 503.
func (s *Sharing) ownerAnswersLock(inst *instance.Instance) lock.ErrorLocker {
	return config.Lock().ReadWrite(inst, "sharings/"+s.SID+"/answer")
}

// lockBefore takes the lock, unless the deadline comes first.
func lockBefore(mu lock.ErrorLocker, deadline time.Time) error {
	locked := make(chan error, 1)
	go func() { locked <- mu.Lock() }()
	select {
	case err := <-locked:
		return err
	case <-time.After(time.Until(deadline)):
		go func() {
			if <-locked == nil {
				mu.Unlock()
			}
		}()
		return lock.ErrTooManyRetries
	}
}

// saveAnswer saves the member and the credentials of an answer, or returns
// ErrAlreadyAccepted if the invitation has changed meanwhile. The other writers
// of the sharing do not all take the lock, hence the retries.
func (s *Sharing) saveAnswer(inst *instance.Instance, i int, loaded Credentials, deadline time.Time) error {
	mu := s.ownerAnswersLock(inst)
	if err := lockBefore(mu, deadline); err != nil {
		return err
	}
	defer mu.Unlock()
	latest, err := FindSharing(inst, s.SID)
	if err != nil {
		return err
	}
	refused := false
	reconcile := func(latest *Sharing) bool {
		// Another answer, or a revocation, has been saved meanwhile, the
		// member has a token for rights they no longer have, or has given
		// another instance.
		refused = latest.Credentials[i].State != loaded.State ||
			latest.Credentials[i].InboundClientID != loaded.InboundClientID ||
			latest.Members[i+1].ReadOnly != s.Members[i+1].ReadOnly ||
			latest.Members[i+1].Instance != s.Members[i+1].Instance
		if refused {
			return true
		}
		// Only what the answer changes: the rest may have changed meanwhile
		latest.Members[i+1].Status = s.Members[i+1].Status
		latest.Members[i+1].PublicName = s.Members[i+1].PublicName
		latest.Credentials[i] = s.Credentials[i]
		latest.Active = s.Active
		return false
	}
	if !reconcile(latest) {
		if err := updateSharingWithConflictRetry(inst, latest, 3, reconcile); err != nil {
			return err
		}
	}
	if refused {
		return ErrAlreadyAccepted
	}
	*s = *latest
	return nil
}

// ProcessAnswer takes somes credentials and update the sharing with those,
// then sets up the sharing for the member who answered.
func (s *Sharing) ProcessAnswer(inst *instance.Instance, creds *APICredentials) (*APICredentials, error) {
	ac, m, err := s.processAnswer(inst, creds)
	if err != nil {
		return nil, err
	}
	go s.Setup(inst, m)
	return ac, nil
}

// processAnswer saves an answer on the owner and returns the credentials for
// the member who answered, and this member.
func (s *Sharing) processAnswer(inst *instance.Instance, creds *APICredentials) (*APICredentials, *Member, error) {
	if !s.Owner || len(s.Members) != len(s.Credentials)+1 {
		return nil, nil, ErrInvalidSharing
	}
	if err := requireOAuthCredentials(creds); err != nil {
		return nil, nil, err
	}
	if creds.State == "" {
		return nil, nil, ErrInvalidSharing
	}
	deadline := time.Now().Add(answerDeadline)
	for i, c := range s.Credentials {
		if c.State == creds.State {
			// The member can answer again if they have lost our response. But
			// the state is sent by mail: someone else must not take their place.
			if c.Client != nil {
				if err := s.checkIssuedByMember(&s.Members[i+1], creds); err != nil {
					return nil, nil, err
				}
			}
			// Stage member changes on a local copy and only write them back
			// once OAuth client + access token are minted, so a failure mid-way
			// leaves the sharing untouched instead of partially mutated.
			member := s.Members[i+1]
			// An answer given again, its response lost, adds nobody.
			wasReady := member.Status == MemberStatusReady
			member.Status = MemberStatusReady
			member.PublicName = creds.PublicName
			ac := APICredentials{
				CID: s.SID,
				Credentials: &Credentials{
					XorKey: c.XorKey,
				},
			}
			// Create the credentials for the recipient
			cli, err := CreateOAuthClient(inst, &member)
			if err != nil {
				return nil, nil, err
			}
			ac.Credentials.Client = ConvertOAuthClient(cli)
			var verb permission.VerbSet
			// In case of read-only, the recipient only needs read access on the
			// sharing, e.g. to notify the sharer of a revocation
			if s.ReadOnlyRules() || s.Members[i+1].ReadOnly {
				verb = permission.Verbs(permission.GET)
			} else {
				verb = permission.ALL
			}
			token, err := CreateAccessToken(inst, cli, s.SID, verb)
			if err != nil {
				return nil, nil, err
			}
			ac.Credentials.AccessToken = token

			s.Members[i+1] = member
			s.Credentials[i].Client = creds.Client
			s.Credentials[i].AccessToken = creds.AccessToken
			s.Credentials[i].InboundClientID = cli.ClientID
			// Saved with the answer: the member syncs with the previous client
			// until then, and a revocation must find it after.
			if c.InboundClientID != "" {
				s.Credentials[i].PreviousInboundClientIDs = append(slices.Clone(c.PreviousInboundClientIDs), c.InboundClientID)
			}

			// Update the contact to fill the name if missing
			if email := s.Members[i+1].Email; email != "" {
				if c, err := contact.FindByEmail(inst, email); err == nil {
					if err := c.AddNameIfMissing(inst, s.Members[i+1].PublicName, email); err != nil {
						inst.Logger().WithNamespace("sharing").
							Warnf("Error on saving contact: %s", err)
					}
				}
			}

			s.Active = true
			if err := s.saveAnswer(inst, i, c, deadline); err != nil {
				refused := &Credentials{InboundClientID: cli.ClientID}
				if err := DeleteOAuthClient(inst, &member, refused); err != nil {
					inst.Logger().WithNamespace("sharing").
						Warnf("Cannot delete the client of a refused answer: %s", err)
				}
				return nil, nil, err
			}
			s.deletePreviousClients(inst, i)
			if !wasReady {
				s.driveMemberChanged(inst, MemberAdded, &s.Members[i+1])
			}
			if creds.Bitwarden != nil {
				if err := s.SaveBitwarden(inst, &s.Members[i+1], creds.Bitwarden); err != nil {
					// The answer is saved: a CouchDB conflict sent as it is would
					// make the recipient delete the client of this answer. The
					// sentinel stays bare, as wrapErrors matches it by equality.
					inst.Logger().WithNamespace("sharing").
						Warnf("Cannot save the bitwarden member: %s", err)
					return nil, nil, ErrInternalServerError
				}
			}
			return &ac, &s.Members[i+1], nil
		}
	}
	return nil, nil, ErrMemberNotFound
}

// ChangeOwnerAddress is used when the owner of the sharing has moved their
// instance to a new URL and the other members of the sharing are informed of
// the new URL.
func (s *Sharing) ChangeOwnerAddress(inst *instance.Instance, params APIMoved) error {
	oldInstance := s.Members[0].Instance
	s.Members[0].Instance = params.NewInstance
	// The moved sharing of the owner starts again from the first revision
	s.MembersRevision = 0
	s.Credentials[0].AccessToken.AccessToken = params.AccessToken
	s.Credentials[0].AccessToken.RefreshToken = params.RefreshToken
	updateContactAddress(inst, s.Members[0].Email, oldInstance, params.NewInstance)
	return couchdb.UpdateDoc(inst, s)
}

// ChangeMemberAddress is used when a recipient of the sharing has moved their
// instance to a new URL and the owner if informed of the new URL.
func (s *Sharing) ChangeMemberAddress(inst *instance.Instance, m *Member, params APIMoved) error {
	oldInstance := m.Instance
	m.Instance = params.NewInstance
	for i := range s.Members {
		if i == 0 {
			continue
		}
		if m.Same(s.Members[i]) {
			s.Credentials[i-1].AccessToken.AccessToken = params.AccessToken
			s.Credentials[i-1].AccessToken.RefreshToken = params.RefreshToken
		}
	}
	updateContactAddress(inst, m.Email, oldInstance, params.NewInstance)
	return couchdb.UpdateDoc(inst, s)
}

func updateContactAddress(inst *instance.Instance, email, oldInstance, newInstance string) {
	if email == "" {
		return
	}
	c, err := contact.FindByEmail(inst, email)
	if err != nil {
		return
	}
	_ = c.ChangeCozyURL(inst, oldInstance, newInstance)
}

// RefreshToken is used after a failed request with a 4xx error code.
// ShouldRefreshToken reports whether a failed request can be fixed by
// refreshing the OAuth token and retrying it: the stack reports an expired
// or invalid token with a 400, a 401 can happen when a cross-host redirect
// strips the Authorization header, and a 410 Gone means the instance has
// moved.
func ShouldRefreshToken(status int) bool {
	switch status {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusGone:
		return true
	}
	return false
}

// It checks if the targeted instance has moved, and tries on the new instance
// if it is the case. And, if needed, it renews the access token and retries
// the request.
func RefreshToken(
	inst *instance.Instance,
	res *http.Response,
	reqErr error,
	s *Sharing,
	m *Member,
	creds *Credentials,
	opts *request.Options,
	body []byte,
) (*http.Response, error) {
	oldInstance := m.Instance
	if oldInstance != "" {
		defer func() {
			// A 410 with no new address leaves the instance empty
			if m.Instance != oldInstance && m.Instance != "" {
				updateContactAddress(inst, m.Email, oldInstance, m.Instance)
			}
		}()
	}
	// Check if a redirect occurred (e.g., 302 redirect to new domain).
	// When Go's http.Client follows a redirect to a different host, it strips
	// the Authorization header for security. This causes 401 Unauthorized on
	// the new domain. We detect this by comparing the final URL with the original.
	// We only check on 401 to avoid false positives on other 4xx errors.
	// The owner of a drive never learns the address of a member from the
	// answers of their Cozy: this address gives the rights of the member that
	// has it in the other sharings, and the answers are not verified.
	learn := !(s.Drive && s.Owner)
	if learn && res != nil && res.StatusCode == http.StatusUnauthorized {
		if res.Request != nil && res.Request.URL != nil {
			finalHost := res.Request.URL.Host
			if finalHost != "" && finalHost != opts.Domain {
				// Redirect detected - update member instance to the new domain
				newURL := &url.URL{Scheme: res.Request.URL.Scheme, Host: finalHost}
				m.Instance = newURL.String()
				opts.Scheme = newURL.Scheme
				opts.Domain = newURL.Host
				inst.Logger().WithNamespace("sharing").
					Infof("Detected redirect from %s to %s, updating member instance", opts.Domain, m.Instance)
			}
		}
	}

	if err, ok := reqErr.(*request.Error); learn && ok && err.Status == http.StatusText(http.StatusGone) {
		tryUpdateMemberInstance(err, m, opts)
	}
	if !s.Owner && len(s.Members) > 0 && m == &s.Members[0] && m.Instance != oldInstance {
		// The moved sharing of the owner starts again from the first revision.
		// Saved by the refresh below.
		s.MembersRevision = 0
	}

	if err := creds.Refresh(inst, s, m); err != nil {
		return nil, err
	}
	// Safety check: credentials may have been cleared by a concurrent revocation
	if creds.AccessToken == nil {
		return nil, ErrNoOAuthClient
	}
	opts.Headers["Authorization"] = "Bearer " + creds.AccessToken.AccessToken
	if body != nil {
		opts.Body = bytes.NewReader(body)
	}
	res, err := request.Req(opts)
	if res != nil && res.StatusCode/100 == 5 {
		return nil, ErrInternalServerError
	}
	return res, err
}

func tryUpdateMemberInstance(reqErr *request.Error, m *Member, opts *request.Options) {
	m.Instance = reqErr.Title
	u, err := url.Parse(m.Instance)
	if err != nil {
		return
	}
	opts.Scheme = u.Scheme
	opts.Domain = u.Host
}

// ParseRequestError is used to parse an error in a request.Options, and it
// keeps the new instance URL when a Cozy has moved in Title.
func ParseRequestError(res *http.Response, body []byte) error {
	if res.StatusCode != http.StatusGone {
		return &request.Error{
			Status: http.StatusText(res.StatusCode),
			Title:  http.StatusText(res.StatusCode),
			Detail: string(body),
		}
	}

	var errors struct {
		List jsonapi.ErrorList `json:"errors"`
	}
	if err := json.Unmarshal(body, &errors); err != nil {
		return &request.Error{
			Status: http.StatusText(res.StatusCode),
			Title:  http.StatusText(res.StatusCode),
			Detail: string(body),
		}
	}
	var newInstance string
	if len(errors.List) == 1 && errors.List[0].Links != nil && errors.List[0].Links.Related != "" {
		newInstance = errors.List[0].Links.Related
	}
	return &request.Error{
		Status: http.StatusText(res.StatusCode),
		Title:  newInstance,
		Detail: string(body),
	}
}

// TryTokenForMovedSharing is used when a Cozy has been moved, and a sharing
// was not updated on the other Cozy for some reasons. When the other Cozy will
// try to make a request to the source Cozy, it will get a 410 Gone error. This
// error will also tell it the URL of the new Cozy. Thus, it can try to refresh
// the token on the destination Cozy. And, as the refresh token was emitted on
// the source Cozy (and not the target Cozy), we need to do some tricks to
// manage this refresh. This function is here for that.
func TryTokenForMovedSharing(i *instance.Instance, c *oauth.Client, token string) (string, permission.Claims, bool) {
	// Extract the sharing ID from the scope of the refresh token
	claims := permission.Claims{}
	if token == "" {
		return "", claims, false
	}
	_, _, err := new(jwt.Parser).ParseUnverified(token, &claims)
	if err != nil {
		return "", claims, false
	}
	parts := strings.Split(claims.Scope, ":")
	if len(parts) != 3 || parts[0] != consts.Sharings {
		return "", claims, false
	}
	// The token is not verified here, and its scope is copied to the new
	// tokens: it must not carry any other rule or value than the sharing.
	rules, err := permission.UnmarshalScopeString(claims.Scope)
	if err != nil || len(rules) != 1 || len(rules[0].Values) != 1 {
		return "", claims, false
	}

	// Find the sharing and check that it has been moved from another instance
	s, err := FindSharing(i, parts[2])
	if err != nil || s.MovedFrom == "" {
		return "", claims, false
	}
	clientID := c.ClientID
	if clientID == "" {
		clientID = c.CouchID
	}
	isInbound := slices.ContainsFunc(s.Credentials, func(cred Credentials) bool {
		return cred.InboundClientID != "" && cred.InboundClientID == clientID
	})
	if !isInbound {
		return "", claims, false
	}
	validUntil := s.UpdatedAt.Add(consts.AccessTokenValidityDuration)
	if validUntil.Before(time.Now().UTC()) {
		// This trick is only accepted in the week following the move, not after
		return "", claims, false
	}

	// Call the other instance and check the response
	q := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {token},
		"client_id":     {clientID},
		"client_secret": {c.ClientSecret},
	}
	payload := strings.NewReader(q.Encode())
	req, err := http.NewRequest("POST", s.MovedFrom+"/auth/access_token", payload)
	if err != nil {
		return "", claims, false
	}
	req.Header.Add(echo.HeaderContentType, echo.MIMEApplicationForm)
	req.Header.Add(echo.HeaderAccept, echo.MIMEApplicationJSON)
	res, err := safehttp.ClientWithKeepAlive.Do(req)
	if err != nil {
		return "", claims, false
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", claims, false
	}
	body := &auth.AccessToken{}
	// This call skips request.Req and its bound on the body.
	if err = json.NewDecoder(io.LimitReader(res.Body, request.MaxJSONBody)).Decode(&body); err != nil || body.AccessToken == "" {
		return "", claims, false
	}
	other := permission.Claims{}
	_, _, err = new(jwt.Parser).ParseUnverified(body.AccessToken, &other)
	if err != nil {
		return "", claims, false
	}

	// Create a new refresh token
	refresh, err := c.CreateJWT(i, consts.RefreshTokenAudience, claims.Scope)
	return refresh, claims, err == nil
}
