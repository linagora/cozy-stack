package pointer

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/cozy/cozy-stack/model/app"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/lock"
	"github.com/cozy/cozy-stack/pkg/prefixer"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	amqp "github.com/rabbitmq/amqp091-go"
)

const (
	docsSender = "docs-side-service"
	docsMIME   = "application/vnd.twake.docs"
	docsSlug   = "docs"
)

var errPersonalEnsureNotApplied = errors.New("personal pointer observed but ensure not applied")

func init() {
	rabbitmq.RegisterScopedHandler(Queue, func(s rabbitmq.ConsumerScope) rabbitmq.Handler {
		p := s.PersonalEnsure
		if !p.Enabled || !p.ExclusiveDocsIngress || s.ContextName == "" || s.Exchange != rabbitmq.ExchangeDrive ||
			len(s.Bindings) != 1 || s.Bindings[0] != RoutingKeyBatch {
			return nil
		}
		for _, v := range []string{p.Organization, p.InstanceID, p.Domain} {
			if v == "" || strings.TrimSpace(v) != v {
				return nil
			}
		}
		// Service writers do not yet share an exclusion mechanism.
		return docsDelivery{policy: p, contextName: s.ContextName}
	})
}

// A first attempt requires exclusion of all writers to the instance, its
// Files, storage, app, binding, mark and drive scope until release. Only
// visibility-only changes may race the final check. Ingress exclusivity
// is unrelated. An uncertain publication must not be reserved again.
type personalCreationGuard interface {
	reserve(instanceID, document string) (release func(), err error)
}

type docsDelivery struct {
	guard       personalCreationGuard
	policy      config.PersonalEnsure
	contextName string
}

func (h docsDelivery) Handle(ctx context.Context, d amqp.Delivery) error {
	// Origin is a deployment invariant of this node's exclusive ingress,
	// never inferred from delivery properties, headers, routing or JSON.
	if !h.policy.Enabled || !h.policy.ExclusiveDocsIngress {
		return errPersonalEnsureUnavailable
	}
	if d.Exchange != rabbitmq.ExchangeDrive || d.RoutingKey != RoutingKeyBatch {
		return rabbitmq.ErrMalformed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	b, err := ParseBatch(d.Body)
	if err != nil {
		return err
	}
	if len(b.Items) != 1 || b.App != docsSender || b.Mime != docsMIME {
		return malformed("unsupported personal ensure envelope")
	}
	it := &b.Items[0]
	if it.Instance != h.policy.Domain || it.DocExternalID != strings.TrimSpace(it.DocExternalID) ||
		!isInitialPersonalEnsure(*it) || it.check(b) != nil {
		return malformed("unsupported personal ensure item")
	}
	var reservation *personalReservation
	if h.guard != nil {
		if d.Redelivered {
			return errPersonalCreationUncoordinated
		}
		release, err := h.guard.reserve(h.policy.InstanceID, it.DocExternalID)
		if err != nil || release == nil {
			return errPersonalCreationUncoordinated
		}
		defer release()
		reservation = &personalReservation{instanceID: h.policy.InstanceID, document: it.DocExternalID}
	}
	// Only the Docs service can designate the owned root document.
	// The receiving node selects the instance independently of that command.
	consumer := personalEnsureConsumer{authorizedApplication: func(context.Context) (personalEnsureTarget, func(*Batch, *BatchItem) error, error) {
		var inst instance.Instance
		err := couchdb.GetDoc(prefixer.GlobalPrefixer, consts.Instances, h.policy.InstanceID, &inst)
		name := inst.GetContextName()
		if name == "" {
			name = "default"
		}
		if err != nil || inst.ID() != h.policy.InstanceID || inst.Rev() == "" || inst.Blocked || inst.IsOrganizationInstance() ||
			inst.DomainName() != h.policy.Domain || inst.GetOrgID() != h.policy.Organization || name != h.contextName {
			return personalEnsureTarget{}, nil, errPersonalEnsureUnavailable
		}
		target := personalEnsureTarget{instance: inst.DomainName(), document: it.DocExternalID, app: docsSender, mime: docsMIME}
		return target, func(batch *Batch, item *BatchItem) error {
			// Serialize participating commands, not ordinary Files or share writes.
			mu := config.Lock().ReadWrite(&inst, "pointers")
			if reservation != nil && !lock.IsInMemoryReadWrite(mu) {
				return errPersonalCreationUncoordinated
			}
			if err := mu.Lock(); err != nil {
				return errPersonalEnsureUnavailable
			}
			defer mu.Unlock()
			if err := ctx.Err(); err != nil {
				return err
			}
			return target.applyPersonalEnsure(&inst, batch, item, reservation)
		}, nil
	}}
	// Dispatch can absorb a definitive refusal. Only a confirmed create counts.
	if err := consumer.Handle(ctx, d); err != nil {
		return err
	}
	if reservation != nil && reservation.created != nil {
		return nil
	}
	return errPersonalEnsureNotApplied
}

func (target personalEnsureTarget) applyPersonalEnsure(inst *instance.Instance, b *Batch, it *BatchItem, reservation *personalReservation) error {
	manifest, err := app.GetWebappBySlug(inst, docsSlug)
	if err != nil || manifest.ID() != consts.Apps+"/"+docsSlug || manifest.Rev() == "" ||
		manifest.Slug() != docsSlug || manifest.State() != app.Ready || !validFolder(manifest.MagicFolderName("")) {
		return errPersonalEnsureUnavailable
	}
	if !manifest.HasExactIntent("OPEN", docsMIME) {
		return errPersonalEnsureUnavailable
	}
	var binding couchdb.JSONDoc
	if couchdb.GetDoc(inst, consts.PointerFolders, docsSlug, &binding) != nil || binding.ID() != docsSlug || binding.Rev() == "" {
		return errPersonalEnsureUnavailable
	}
	id, _ := binding.M["directory_id"].(string)
	if id == "" || id == consts.RootDirID {
		return errPersonalEnsureUnavailable
	}
	dir, err := privateFolder(inst, id)
	if err != nil || dir == nil || dir.Rev() == "" {
		return errPersonalEnsureUnavailable
	}
	// Read only the existing personal mark. Unknown freshness cannot authorize
	// a first write, including when the sync store has not been installed.
	var mark couchdb.JSONDoc
	key := "personal-" + strings.ReplaceAll(docsMIME, "/", "_")
	if couchdb.GetDoc(inst, "io.cozy.files.pointer.syncs", key, &mark) != nil || mark.ID() != key || mark.Rev() == "" {
		return errPersonalEnsureUnavailable
	}
	raw, _ := mark.M["asOf"].(string)
	asOf, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil || asOf.IsZero() {
		return errPersonalEnsureUnavailable
	}
	state, file, err := target.selectDocument(inst, asOf, b, it)
	if err == nil && state == personalDocumentAbsent {
		if reservation == nil {
			return errPersonalCreationUncoordinated
		}
		return reservation.create(inst, dir, binding.Rev(), it)
	}
	if errors.Is(err, errOutsidePersonalEnsureScope) {
		return err
	}
	if err != nil || state != personalDocumentExisting || file == nil || file.DirID != id ||
		file.Pointer == nil || file.Pointer.Role != "owner" {
		return errPersonalEnsureUnavailable
	}
	// Reading a matching pointer is not a receipt for an applied command.
	return errPersonalEnsureNotApplied
}
