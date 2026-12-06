package pointer

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
)

// describeRequest is the payload of drive.sharing.describe.
type describeRequest struct {
	Instance  string `json:"instance"`
	SharingID string `json:"sharing_id"`
}

// describe publishes the state of a shared drive its owner holds. A drive the
// instance does not own, or no longer has, publishes nothing.
func describe(body []byte) error {
	var req describeRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return describeMalformed("%s", err)
	}
	req.Instance = strings.TrimSpace(req.Instance)
	req.SharingID = strings.TrimSpace(req.SharingID)
	if req.Instance == "" || req.SharingID == "" {
		return describeMalformed("missing instance or sharing_id")
	}
	inst, err := lifecycle.GetInstance(req.Instance)
	if err != nil {
		if errors.Is(err, instance.ErrNotFound) {
			log.WithDomain(req.Instance).Warnf("describe %s: unknown instance", req.SharingID)
			return nil
		}
		return err
	}
	// The time of the list: a change made while it is read is newer than it
	at := time.Now()
	s, err := sharing.FindSharing(inst, req.SharingID)
	if err != nil {
		if couchdb.IsNotFoundError(err) || couchdb.IsNoDatabaseError(err) {
			log.WithDomain(inst.Domain).Warnf("describe %s: no such sharing", req.SharingID)
			return nil
		}
		return err
	}
	if !s.Drive || !s.Owner {
		log.WithDomain(inst.Domain).Warnf("describe %s: not a shared drive this instance owns", req.SharingID)
		return nil
	}
	return s.EmitDriveState(inst, at)
}

func describeMalformed(format string, args ...any) error {
	return fmt.Errorf("%s: %w: %s", RoutingKeyDescribe, rabbitmq.ErrMalformed, fmt.Sprintf(format, args...))
}
