package sharing

import (
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
)

// setupRecipient adds the triggers of a synchronized share on a recipient,
// and its directory when no file will come to create it.
func (syncMode) setupRecipient(inst *instance.Instance, s *Sharing) error {
	inst.Logger().WithNamespace("sharing").
		Debugf("Setup receiver on %#v", inst)

	mu := config.Lock().ReadWrite(inst, "sharings/"+s.SID)
	if err := mu.Lock(); err != nil {
		return err
	}
	defer mu.Unlock()

	if err := couchdb.EnsureDBExist(inst, consts.Shared); err != nil {
		return err
	}
	if err := s.AddTrackTriggers(inst); err != nil {
		return err
	}
	withFiles := s.FirstFilesRule() != nil
	if !s.ReadOnly() {
		if err := s.AddReplicateTrigger(inst); err != nil {
			return err
		}
		if withFiles {
			if err := s.AddUploadTrigger(inst); err != nil {
				return err
			}
		}
	}
	// The sharing directory is created when the stack receives the
	// first file (it allows to not create it if it's just a file that
	// is shared, not a directory or an album). But, for an empty
	// directory, no files are sent, so we need to create it now.
	if withFiles && s.NbFiles == 0 {
		if _, err := s.GetSharingDir(inst); err != nil {
			return err
		}
	}
	return nil
}

// setupRecipient does nothing for a drive: its recipient has only a shortcut,
// which is created when the drive is accepted.
func (driveMode) setupRecipient(inst *instance.Instance, s *Sharing) error {
	return nil
}

// setupMember prepares io.cozy.shared and the triggers on the owner, and
// sends the documents to the member. It logs its errors.
func (syncMode) setupMember(inst *instance.Instance, s *Sharing, m *Member) {
	if err := couchdb.EnsureDBExist(inst, consts.Shared); err != nil {
		inst.Logger().WithNamespace("sharing").
			Warnf("Can't ensure io.cozy.shared exists (%s): %s", s.SID, err)
	}
	if rule := s.FirstFilesRule(); rule != nil && rule.Selector != couchdb.SelectorReferencedBy {
		if err := s.AddReferenceForSharing(inst, rule); err != nil {
			inst.Logger().WithNamespace("sharing").
				Warnf("Error on referenced_by for the sharing root (%s): %s", s.SID, err)
		}
	}

	if err := s.AddTrackTriggers(inst); err != nil {
		inst.Logger().WithNamespace("sharing").
			Warnf("Error on setup of track triggers (%s): %s", s.SID, err)
	}
	if s.Triggers.ReplicateID == "" {
		for i, rule := range s.Rules {
			if err := s.InitialIndex(inst, rule, i); err != nil {
				inst.Logger().Warnf("Error on initial copy for %s (%s): %s", rule.Title, s.SID, err)
			}
		}
	}
	if err := s.AddReplicateTrigger(inst); err != nil {
		inst.Logger().WithNamespace("sharing").
			Warnf("Error on setup replicate trigger (%s): %s", s.SID, err)
	}
	if s.FirstFilesRule() != nil {
		if err := s.AddUploadTrigger(inst); err != nil {
			inst.Logger().WithNamespace("sharing").
				Warnf("Error on setup upload trigger (%s): %s", s.SID, err)
		}
	}
	if err := s.InitialReplication(inst, m); err != nil {
		inst.Logger().WithNamespace("sharing").
			Warnf("Error on initial replication (%s): %s", s.SID, err)
		s.retryWorker(inst, "share-replicate", 0)
		if s.FirstFilesRule() != nil {
			s.retryWorker(inst, "share-upload", 1) // 1, so that it will start after share-replicate
		}
	} else if s.FirstFilesRule() != nil {
		if err := s.InitialUpload(inst, m); err != nil {
			inst.Logger().WithNamespace("sharing").
				Warnf("Error on initial upload (%s): %s", s.SID, err)
			s.retryWorker(inst, "share-upload", 0)
		}
	}
}

// setupMember does nothing for a drive: its files stay on the owner.
func (driveMode) setupMember(inst *instance.Instance, s *Sharing, m *Member) {}
