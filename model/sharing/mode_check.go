package sharing

import "github.com/cozy/cozy-stack/model/instance"

func (syncMode) check(inst *instance.Instance, s *Sharing, skipFSConsistency bool) ([]map[string]interface{}, error) {
	accepted := s.hasReadyMember()
	membersChecks, validMembers := s.checkSharingMembers()
	checks := membersChecks
	checks = append(checks, s.checkSharingTriggers(inst, accepted)...)
	checks = append(checks, s.checkSharingCredentials()...)
	if len(checks) > 0 || !s.Owner || !s.Active {
		return checks, nil
	}

	parentSharingID, err := findParentFileSharingID(inst, s)
	if err != nil {
		return checks, err
	} else if parentSharingID != "" {
		return append(checks, map[string]interface{}{
			"id":             s.SID,
			"type":           "sharing_in_sharing",
			"instance":       inst.Domain,
			"parent_sharing": parentSharingID,
		}), nil
	}

	rule := s.FirstFilesRule()
	if s.Initial || s.ReadOnly() || !accepted || rule == nil {
		return checks, nil
	}

	ownerDocs, err := FindMatchingDocs(inst, *rule)
	if err != nil {
		return append(checks, map[string]interface{}{
			"id":    s.SID,
			"type":  "missing_matching_docs_for_owner",
			"error": err.Error(),
		}), nil
	}

	for _, m := range validMembers {
		ms, err := FindSharing(m, s.ID())
		if err != nil {
			checks = append(checks, map[string]interface{}{
				"id":     s.SID,
				"type":   "missing_sharing_for_member",
				"member": m.Domain,
				"error":  err.Error(),
			})
			continue
		}

		if !ms.Active {
			continue
		}

		parentSharingID, err := findParentFileSharingID(m, ms)
		if err != nil {
			return checks, err
		} else if parentSharingID != "" {
			checks = append(checks, map[string]interface{}{
				"id":             ms.SID,
				"type":           "sharing_in_sharing",
				"instance":       m.Domain,
				"parent_sharing": parentSharingID,
			})
			continue
		}

		if !skipFSConsistency {
			checks = append(checks, s.checkSharingTreesConsistency(inst, ownerDocs, m, ms)...)
		}
	}
	return checks, nil
}

func (driveMode) check(inst *instance.Instance, s *Sharing, skipFSConsistency bool) ([]map[string]interface{}, error) {
	checks, validMembers := s.checkSharingMembers()
	if !s.Owner {
		// On a member's instance, check that the drive token exists, and
		// that the owner still knows this member.
		credentialsChecks := s.checkSharingCredentials()
		checks = append(checks, credentialsChecks...)
		if len(credentialsChecks) == 0 {
			revokedChecks, err := s.checkDriveRevokedByOwner()
			if err != nil {
				return checks, err
			}
			checks = append(checks, revokedChecks...)
		}
		return checks, nil
	}
	// A drive can be shared inside another sharing: there is no check of a
	// parent sharing here.
	if len(checks) > 0 || !s.Active || s.Initial || s.ReadOnly() ||
		!s.hasReadyMember() || s.FirstFilesRule() == nil {
		return checks, nil
	}

	// Validate that the drive root exists and is not trashed in owner VFS
	if ownerChecks := s.checkDriveOwnerRoot(inst); len(ownerChecks) > 0 {
		return append(checks, ownerChecks...), nil
	}

	// Check each ready member on their instance for drive consistency
	for _, m := range validMembers {
		ms, err := FindSharing(m, s.ID())
		if err != nil {
			checks = append(checks, map[string]interface{}{
				"id":     s.SID,
				"type":   "missing_sharing_for_member",
				"member": m.Domain,
				"error":  err.Error(),
			})
			continue
		}

		// Skip members whose sharing doc is not active yet
		if !ms.Active {
			continue
		}

		// Validate member's drive rules, token authentication, and shortcut file
		checks = append(checks, s.checkDriveMemberConsistency(inst, m, ms, skipFSConsistency)...)
	}
	return checks, nil
}
