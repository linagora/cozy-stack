package sharings

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/pkg/jsonapi"
	"github.com/cozy/cozy-stack/web/middlewares"
	"github.com/labstack/echo/v4"
)

// AddReadOnly is used to downgrade a read-write member to read-only
func AddReadOnly(c echo.Context) error {
	inst := middlewares.GetInstance(c)
	sharingID := c.Param("sharing-id")
	s, err := sharing.FindSharing(inst, sharingID)
	if err != nil {
		return wrapErrors(err)
	}
	index, err := strconv.Atoi(c.Param("index"))
	if err != nil {
		return jsonapi.InvalidParameter("index", err)
	}
	if index == 0 || index >= len(s.Members) {
		return jsonapi.InvalidParameter("index", errors.New("Invalid index"))
	}
	if _, err = checkCreatePermissions(c, s); err != nil {
		// It can be a delegated call from a member to the owner
		if err = authorizeDelegatedReadOnlyChange(c, s, index, true); err != nil {
			return err
		}
	}
	if s.Owner {
		if err = s.AddReadOnlyFlag(inst, index); err != nil {
			return wrapErrors(err)
		}
		s.NotifyRecipients(inst)
	} else {
		if err = s.DelegateAddReadOnlyFlag(inst, index); err != nil {
			return wrapErrors(err)
		}
	}
	return c.NoContent(http.StatusNoContent)
}

// DowngradeToReadOnly is used to receive the credentials for pushing last changes
// on an instance of a recipient before going to read-only mode
func DowngradeToReadOnly(c echo.Context) error {
	inst := middlewares.GetInstance(c)
	sharingID := c.Param("sharing-id")
	s, err := sharing.FindSharing(inst, sharingID)
	if err != nil {
		return wrapErrors(err)
	}
	var creds sharing.APICredentials
	if _, err = jsonapi.Bind(c.Request().Body, &creds); err != nil {
		return jsonapi.BadJSON()
	}
	if err = s.DowngradeToReadOnly(inst, &creds); err != nil {
		return wrapErrors(err)
	}
	return c.NoContent(http.StatusNoContent)
}

// RemoveReadOnly is used to give read-write to a member that had the read-only flag
func RemoveReadOnly(c echo.Context) error {
	inst := middlewares.GetInstance(c)
	sharingID := c.Param("sharing-id")
	s, err := sharing.FindSharing(inst, sharingID)
	if err != nil {
		return wrapErrors(err)
	}
	index, err := strconv.Atoi(c.Param("index"))
	if err != nil {
		return jsonapi.InvalidParameter("index", err)
	}
	if index == 0 || index >= len(s.Members) {
		return jsonapi.InvalidParameter("index", errors.New("Invalid index"))
	}
	if _, err = checkCreatePermissions(c, s); err != nil {
		// It can be a delegated call from a member to the owner
		if err = authorizeDelegatedReadOnlyChange(c, s, index, false); err != nil {
			return err
		}
	}
	if s.Owner {
		if err = s.RemoveReadOnlyFlag(inst, index); err != nil {
			return wrapErrors(err)
		}
		s.NotifyRecipients(inst)
	} else {
		if err = s.DelegateRemoveReadOnlyFlag(inst, index); err != nil {
			return wrapErrors(err)
		}
	}
	return c.NoContent(http.StatusNoContent)
}

// authorizeDelegatedReadOnlyChange checks a call from a member to add (or
// remove) the read-only flag of the member at index. Every read-write member
// holds io.cozy.sharings:ALL for the replication, and a member made read-only
// keeps it for an hour to send its last changes.
func authorizeDelegatedReadOnlyChange(c echo.Context, s *sharing.Sharing, index int, add bool) error {
	if err := hasSharingWritePermissions(c); err != nil {
		return err
	}
	member, err := requestMember(c, s)
	if err != nil {
		return wrapErrors(err)
	}
	// A member can always make themselves read-only.
	if add && member == &s.Members[index] {
		return nil
	}
	// Only the members of an open sharing or a drive manage the others.
	if (!s.Open && !s.Drive) || member.ReadOnly {
		return echo.NewHTTPError(http.StatusForbidden)
	}
	return nil
}

// UpgradeToReadWrite is used to receive the credentials for pushing updates on
// an instance of a recipient that was in read-only mode
func UpgradeToReadWrite(c echo.Context) error {
	inst := middlewares.GetInstance(c)
	sharingID := c.Param("sharing-id")
	s, err := sharing.FindSharing(inst, sharingID)
	if err != nil {
		return wrapErrors(err)
	}
	var creds sharing.APICredentials
	if _, err = jsonapi.Bind(c.Request().Body, &creds); err != nil {
		return jsonapi.BadJSON()
	}
	if err = s.UpgradeToReadWrite(inst, &creds); err != nil {
		return wrapErrors(err)
	}
	return c.NoContent(http.StatusNoContent)
}
