package sharings

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cozy/cozy-stack/model/permission"

	"github.com/cozy/cozy-stack/client"
	"github.com/cozy/cozy-stack/client/request"
	"github.com/cozy/cozy-stack/model/capture"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/note"
	"github.com/cozy/cozy-stack/model/pointer"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/jsonapi"
	"github.com/cozy/cozy-stack/web/files"
	"github.com/cozy/cozy-stack/web/middlewares"
	"github.com/labstack/echo/v4"
)

const (
	jsonAPIContentType = "application/vnd.api+json"
)

type moveRequest struct {
	Source struct {
		Instance  string `json:"instance"`
		SharingID string `json:"sharing_id"`
		FileID    string `json:"file_id"`
		DirID     string `json:"dir_id"`
	} `json:"source"`
	Dest struct {
		Instance  string `json:"instance"`
		SharingID string `json:"sharing_id"`
		DirID     string `json:"dir_id"`
	} `json:"dest"`
	Copy bool `json:"copy,omitempty"`
}

// validateMoveRequest checks the structural validity of a move request and
// returns a 400-style error via jsonapi when invalid.
func validateMoveRequest(req moveRequest) error {
	if req.Source.FileID == "" && req.Source.DirID == "" {
		return jsonapi.BadRequest(errors.New("missing source file_id and dir_id"))
	}
	if req.Source.FileID != "" && req.Source.DirID != "" {
		return jsonapi.BadRequest(errors.New("ambiguous file_id and dir_id are set, please specify only one of them"))
	}
	if req.Dest.DirID == "" {
		return jsonapi.BadRequest(errors.New("missing dest dir_id"))
	}

	hasSourceInstance := req.Source.Instance != ""
	hasDestInstance := req.Dest.Instance != ""
	hasSourceSharing := req.Source.SharingID != ""
	hasDestSharing := req.Dest.SharingID != ""

	if hasSourceInstance && !hasSourceSharing {
		return jsonapi.BadRequest(errors.New("source sharing_id is required when source instance is provided"))
	}
	if hasDestInstance && !hasDestSharing {
		return jsonapi.BadRequest(errors.New("dest sharing_id is required when dest instance is provided"))
	}
	if !hasSourceSharing && !hasDestSharing {
		return jsonapi.BadRequest(errors.New("at least one sharing_id must be provided"))
	}

	return nil
}

func validateFileBackedDriveMoveCopy(req moveRequest, sourceSharing, destSharing *sharing.Sharing) error {
	if sourceSharing != nil && sourceSharing.HasFileDriveRoot() {
		if !req.Copy {
			return jsonapi.NewError(http.StatusUnprocessableEntity, "file-root shared drives only support copy")
		}
		if req.Source.DirID != "" {
			return jsonapi.NewError(http.StatusUnprocessableEntity, "file-root shared drives don't have any directory inside")
		}
		rootID, err := sourceSharing.DriveRootID()
		if err != nil || req.Source.FileID != rootID {
			return jsonapi.NewError(http.StatusUnprocessableEntity, "file-root shared drives can only copy itself")
		}
	}
	if destSharing != nil && destSharing.HasFileDriveRoot() {
		return jsonapi.NewError(http.StatusUnprocessableEntity, "file-root shared drives cannot be used as a destination")
	}
	return nil
}

// MoveHandler is a unified endpoint to move a file or directory between.
// Accepted inputs (JSON body preferred, query params supported for compatibility):
// - Common: file-id, dir-id
// - Source: source-instance + source-sharing_id (both together for shared drives)
// - Destination: dest-instance + dest-sharing_id (both together for shared drives)
// - Copy: boolean flag (default false) - when true, performs copy instead of move (does not delete source)
// For personal drives, only sharing_id is provided (instance is empty).
// At least one sharing_id must be provided.
//
// Also supports a nested JSON structure with source and target objects:
//
//		{
//		  "source": {
//		    "instance": "https://alice.localhost:8080",
//		    "file_id": "file123",
//		    "sharing_id": "sharing123",
//		    "dir_id": "dir456"
//		  },
//		  "dest": {
//		    "instance": "https://alice.localhost:8080",
//	        "sharing_id": "sharing123",
//		    "dir_id": "dir456"
//		  },
//		  "copy": false
//		}
func MoveHandler(c echo.Context) error {
	inst := middlewares.GetInstance(c)

	var req moveRequest
	if err := c.Bind(&req); err != nil {
		return jsonapi.BadRequest(errors.New("error unmarshalling request"))
	}
	if err := validateMoveRequest(req); err != nil {
		return err
	}

	// Authorization: check that we have permissions to the current instance, require whole-type permission
	if err := middlewares.AllowWholeType(c, permission.POST, consts.Files); err != nil {
		return err
	}
	// The checks below are on the member, not on the app: the app must read
	// the source to copy it, and change it to move it.
	if err := middlewares.AllowWholeType(c, sourceMoveVerb(req.Copy), consts.Files); err != nil {
		return err
	}

	sourceInstance := inst
	if req.Source.Instance != "" {
		if err := validateInstanceURL(req.Source.Instance); err != nil {
			return err
		}
		sourceInstance = LocalInstanceFromURL(req.Source.Instance)
	}
	destInstance := inst
	if req.Dest.Instance != "" {
		if err := validateInstanceURL(req.Dest.Instance); err != nil {
			return err
		}
		destInstance = LocalInstanceFromURL(req.Dest.Instance)
	}

	moveDirectory := req.Source.DirID != ""

	if moveDirectory && !req.Copy && sourceInstance != nil {
		dir, err := sourceInstance.VFS().DirByID(req.Source.DirID)
		if err != nil {
			return files.WrapVfsError(err)
		}
		if err := sharing.CheckProvisionedRoot(sourceInstance, dir); err != nil {
			return wrapErrors(err)
		}
	}

	if req.Source.Instance != "" && req.Dest.Instance != "" {
		sourceSharing, err := checkSharedDrivePermission(inst, req.Source.SharingID)
		if err != nil {
			return err
		}
		destSharing, err := checkSharedDrivePermission(inst, req.Dest.SharingID)
		if err != nil {
			return err
		}
		if err := validateFileBackedDriveMoveCopy(req, sourceSharing, destSharing); err != nil {
			return err
		}
		if err := checkMoveSidePermission(inst, sourceInstance, sourceSharing, sourceTargetID(req), sourceMoveVerb(req.Copy)); err != nil {
			return err
		}
		if err := checkMoveSidePermission(inst, destInstance, destSharing, req.Dest.DirID, permission.POST); err != nil {
			return err
		}
		if sourceInstance != nil && destInstance != nil {
			if moveDirectory {
				return moveDirSameStack(c, sourceInstance, destInstance, req.Source.DirID, req.Dest.DirID, sourceSharing, destSharing, req.Copy)
			} else {
				return moveFileSameStack(c, sourceInstance, destInstance, req.Source.FileID, req.Dest.DirID, sourceSharing, destSharing, req.Copy)
			}
		} else {
			if moveDirectory {
				return moveDirBetweenSharedDrives(c, req.Source.Instance, req.Source.DirID, sourceSharing, req.Dest.Instance, req.Dest.DirID, destSharing, req.Copy)
			}
			return moveFileBetweenSharedDrives(c, req.Source.Instance, req.Source.FileID, sourceSharing, req.Dest.Instance, req.Dest.DirID, destSharing, req.Copy)
		}
	} else if req.Source.Instance != "" && req.Dest.Instance == "" {
		s, err := checkSharedDrivePermission(inst, req.Source.SharingID)
		if err != nil {
			return err
		}
		if err := validateFileBackedDriveMoveCopy(req, s, nil); err != nil {
			return err
		}
		if err := checkMoveSidePermission(inst, sourceInstance, s, sourceTargetID(req), sourceMoveVerb(req.Copy)); err != nil {
			return err
		}
		if sourceInstance != nil && destInstance != nil {
			if moveDirectory {
				return moveDirSameStack(c, sourceInstance, destInstance, req.Source.DirID, req.Dest.DirID, s, nil, req.Copy)
			} else {
				return moveFileSameStack(c, sourceInstance, destInstance, req.Source.FileID, req.Dest.DirID, s, nil, req.Copy)
			}
		} else {
			if moveDirectory {
				return moveDirFromSharedDrive(c, inst, req.Source.Instance, req.Source.DirID, req.Dest.DirID, s, req.Copy)
			}
			return moveFileFromSharedDrive(c, inst, req.Source.Instance, req.Source.FileID, req.Dest.DirID, s, req.Copy)
		}
	} else if req.Source.Instance == "" && req.Dest.Instance != "" {
		s, err := checkSharedDrivePermission(inst, req.Dest.SharingID)
		if err != nil {
			return err
		}
		if err := validateFileBackedDriveMoveCopy(req, nil, s); err != nil {
			return err
		}
		if err := checkMoveSidePermission(inst, destInstance, s, req.Dest.DirID, permission.POST); err != nil {
			return err
		}
		if sourceInstance != nil && destInstance != nil {
			if moveDirectory {
				return moveDirSameStack(c, sourceInstance, destInstance, req.Source.DirID, req.Dest.DirID, nil, s, req.Copy)
			} else {
				return moveFileSameStack(c, sourceInstance, destInstance, req.Source.FileID, req.Dest.DirID, nil, s, req.Copy)
			}
		} else {
			if moveDirectory {
				return moveDirToSharedDrive(c, inst, req.Source.DirID, req.Dest.DirID, s, req.Copy)
			}
			return moveFileToSharedDrive(c, inst, req.Dest.DirID, req.Source.FileID, s, req.Copy)
		}
	} else {
		return jsonapi.BadRequest(errors.New("to move files inside personal drive use patch function"))
	}
}

// checkMoveSidePermission asserts the calling instance has effective access
// on one shared-drive side of a move/copy. The resolver runs on hostInst
// (which hosts the target docs) but membership is resolved for callerInst
// (the instance performing the move). For a remote target nothing can be
// decided locally: the remote stack is the only authority.
func checkMoveSidePermission(callerInst, hostInst *instance.Instance, s *sharing.Sharing, targetID string, verb permission.Verb) error {
	if hostInst == nil {
		return nil
	}
	notFound := jsonapi.NotFound(errors.New("shared drive target not found"))
	if !s.Active {
		return notFound
	}
	if s.Owner {
		if hostInst.Domain != callerInst.Domain {
			return notFound
		}
		return checkFileInsideDrive(hostInst, s, targetID)
	}
	if len(s.Credentials) == 0 || s.Credentials[0].DriveToken == "" {
		return notFound
	}
	ownerDrive, err := sharing.FindSharing(hostInst, s.SID)
	if couchdb.IsNotFoundError(err) {
		return notFound
	}
	if err != nil {
		return wrapErrors(err)
	}
	if !ownerDrive.Owner || !ownerDrive.Active || !ownerDrive.Drive {
		return notFound
	}
	member, err := ownerDrive.FindMemberByInteractCode(hostInst, s.Credentials[0].DriveToken)
	if errors.Is(err, sharing.ErrMemberNotFound) || couchdb.IsNotFoundError(err) {
		return notFound
	}
	if err != nil {
		return wrapErrors(err)
	}
	if member.Status != sharing.MemberStatusReady || !callerInst.HasDomain(member.InstanceHost()) {
		return notFound
	}
	if err := checkFileInsideDrive(hostInst, ownerDrive, targetID); err != nil {
		return err
	}
	if ownerDrive.HasFileDriveRoot() && verb != permission.GET {
		return jsonapi.NewError(http.StatusUnprocessableEntity, "file-root shared drives only support copy")
	}
	ea, err := sharing.NewAccessResolver(hostInst).ResolveForRecipient(targetID, callerInst)
	if errors.Is(err, os.ErrNotExist) {
		return notFound
	}
	if err != nil {
		return wrapErrors(err)
	}
	if !ea.CanRead {
		return notFound
	}
	if !ea.Can(verb) {
		return jsonapi.Forbidden(errors.New("insufficient access on the target file or folder"))
	}
	return nil
}

// sourceMoveVerb returns the effective verb required on the source: read for
// a copy, write for a move.
func sourceMoveVerb(copy bool) permission.Verb {
	if copy {
		return permission.GET
	}
	return permission.PATCH
}

// sourceTargetID returns the ID of the moved file or directory.
func sourceTargetID(req moveRequest) string {
	if req.Source.FileID != "" {
		return req.Source.FileID
	}
	return req.Source.DirID
}

// remoteStatusTextCodes maps the English status texts a remote stack may
// return as an unparseable error body (e.g. an HTML error page from a proxy)
// back to a numeric status code. Only the codes meaningful to a move are
// listed.
// We need this because request.Error keeps only strings. Drop this if
// request.Error gains the numeric code
// (.opencode/issues/client-request-error-loses-status-code.md).
var remoteStatusTextCodes = map[string]int{
	"Bad Request":          http.StatusBadRequest,
	"Forbidden":            http.StatusForbidden,
	"Not Found":            http.StatusNotFound,
	"Conflict":             http.StatusConflict,
	"Unprocessable Entity": http.StatusUnprocessableEntity,
	"Bad Gateway":          http.StatusBadGateway,
	"Service Unavailable":  http.StatusServiceUnavailable,
	"Gateway Timeout":      http.StatusGatewayTimeout,
}

// wrapRemoteErr converts a remote client error into a jsonapi error that
// preserves the remote status code, and logs the raw error for the server
// side. request.Error carries the status only as a string: the numeric form
// ("403") for structured jsonapi errors, the English status text as a last
// resort. A remote 401 is mapped to 502: it means the member token was
// rejected by the remote stack, not that the caller's credentials are bad.
// Errors that cannot be classified (remote stack failure,
// network-level error) yield a generic 500: the raw error may carry internal
// URLs, it stays in the logs. `what` describes the failing remote operation
// for the error detail.
func wrapRemoteErr(inst *instance.Instance, err error, what string) error {
	inst.Logger().WithNamespace("move").Warnf("%s: %v", what, err)
	var reqErr *request.Error
	if !errors.As(err, &reqErr) {
		return jsonapi.Errorf(http.StatusInternalServerError, "%s", what)
	}
	code := http.StatusInternalServerError
	numeric := false
	if c, cerr := strconv.Atoi(reqErr.Status); cerr == nil {
		code = c
		numeric = true
	} else if c, ok := remoteStatusTextCodes[reqErr.Status]; ok {
		code = c
	}
	// A remote 401 means the member token was rejected by the remote stack
	// (expired/revoked credentials), not that the caller's own credentials
	// are bad: echoing 401 back could trigger a token refresh against the
	// wrong stack. Surface it as a bad gateway instead.
	if code == http.StatusUnauthorized {
		code = http.StatusBadGateway
	}
	if numeric {
		return jsonapi.Errorf(code, "%s: %s", what, reqErr.Error())
	}
	// The status text means the body could not be parsed (e.g. an HTML error
	// page): only echo back the title, not the raw body.
	return jsonapi.Errorf(code, "%s: %s", what, reqErr.Title)
}

// Same-stack moves (instance ↔ instance)
func moveDirSameStack(c echo.Context, srcInst *instance.Instance, destInst *instance.Instance, sourceDirID string,
	destDirID string, sourceSharing, destSharing *sharing.Sharing, copy bool) error {
	// Resolve source and destination root directories
	srcRoot, err := srcInst.VFS().DirByID(sourceDirID)
	if err != nil {
		return files.WrapVfsError(err)
	}
	_, err = destInst.VFS().DirByID(destDirID)
	if err != nil {
		return files.WrapVfsError(err)
	}

	// When moving (not copying) within the same instance, use a metadata-only
	// update via ModifyDirMetadata.
	if srcInst.Domain == destInst.Domain && !copy {
		patch, err := buildMovePatch(srcInst.VFS(), destDirID, srcRoot.DocName, false)
		if err != nil {
			return err
		}
		fromDrive, known, err := pointer.DriveAbove(srcInst, srcRoot.ID())
		if err != nil {
			srcInst.Logger().WithNamespace("pointer").Warnf("Cannot read the drive of the folder %s: %s", srcRoot.ID(), err)
		}
		newDir, err := vfs.ModifyDirMetadata(srcInst.VFS(), srcRoot, patch)
		if err != nil {
			return files.WrapVfsError(err)
		}
		if destSharing != nil {
			destSharing.LoadDriveRootPathOnUse(destInst)
		}
		recordMoveToDrive(c, destInst, sourceSharing, destSharing, capture.DirItem(newDir))
		if origin := pointerMoveOrigin(c, destInst, destSharing); known && origin != nil {
			if err := pointer.TellFolderMove(destInst, newDir.ID(), fromDrive, *origin, time.Now()); err != nil {
				destInst.Logger().WithNamespace("pointer").Errorf("Cannot tell the pointers of the folder %s: %s", newDir.ID(), err)
			}
		}
		obj := files.NewDir(newDir, destSharing)
		return jsonapi.Data(c, http.StatusCreated, obj, nil)
	}

	dirs, filesToMove, err := planLocalTree(srcInst.VFS(), srcRoot, destDirID)
	if err != nil {
		return files.WrapVfsError(err)
	}
	origin, err := moveOrCopyOrigin(c, destInst, destSharing, copy, filesToMove...)
	if err != nil {
		return jsonapi.InternalServerError(err)
	}

	// Map from source dirID to destination dirID
	srcToDstDirID := make(map[string]string)

	// Create all directories in a single pass, top-down order
	for i, d := range dirs {
		var parentDestID string
		if i == 0 {
			parentDestID = destDirID
		} else {
			var ok bool
			parentDestID, ok = srcToDstDirID[d.DirID]
			if !ok {
				return files.WrapVfsError(errors.New("parent directory mapping missing while creating destination directory"))
			}
		}
		// Ensure unique name for directory
		dirName, err := ensureUniqueName(destInst.VFS(), parentDestID, d.DocName, false)
		if err != nil {
			return files.WrapVfsError(err)
		}
		newDir, err := vfs.NewDirDoc(destInst.VFS(), dirName, parentDestID, d.Tags)
		if err != nil {
			return files.WrapVfsError(err)
		}
		if err := createLocalDir(destInst.VFS(), newDir); err != nil {
			return files.WrapVfsError(err)
		}
		recordCreated(destInst, origin, capture.DirItem(newDir))
		srcToDstDirID[d.DocID] = newDir.DocID
	}

	// Get the created root directory for the response
	newRoot, err := destInst.VFS().DirByID(srcToDstDirID[srcRoot.DocID])
	if err != nil {
		return files.WrapVfsError(err)
	}

	// Copy files and delete sources
	var moved []job.RecentsMovePair
	var pointers []*vfs.FileDoc
	for _, f := range filesToMove {
		// A pointer moved takes its identity, so it goes last, one by one:
		// a failure before leaves each one where it was.
		if !copy && f.Pointer != nil {
			pointers = append(pointers, f)
			continue
		}
		destParentID, ok := srcToDstDirID[f.DirID]
		if !ok {
			return files.WrapVfsError(errors.New("destination parent directory not found while moving file"))
		}
		// When moving a directory we copy files but do not delete sources here
		newFileDoc, err := moveFileSameStackCore(srcInst, destInst, f, destParentID, false, origin, copyOriginOf(c, copy, origin))
		if err != nil {
			return err
		}
		moved = append(moved, job.RecentsMovePair{OldID: f.DocID, NewID: newFileDoc.DocID})
	}
	leftDrives := map[string]*string{}
	var by *capture.Origin
	var entered, enteredName string
	if len(pointers) > 0 {
		by = pointerMoveOrigin(c, destInst, destSharing)
		var known bool
		var err error
		entered, enteredName, known, err = pointer.EnteredDrive(destInst, destDirID)
		if err != nil {
			destInst.Logger().WithNamespace("pointer").Warnf("Cannot read the drive of the folder %s: %s", destDirID, err)
		}
		if !known {
			by = nil
		}
		if err := pointer.PurgeMovedOut(srcInst); err != nil {
			return err
		}
	}
	for _, f := range pointers {
		destParentID, ok := srcToDstDirID[f.DirID]
		if !ok {
			return files.WrapVfsError(errors.New("destination parent directory not found while moving file"))
		}
		left, ok := leftDrives[f.DirID]
		if !ok {
			drive, known, err := pointer.DriveAbove(srcInst, f.DirID)
			if err != nil {
				srcInst.Logger().WithNamespace("pointer").Warnf("Cannot read the drive of the folder %s: %s", f.DirID, err)
			}
			if known {
				left = &drive
			}
			leftDrives[f.DirID] = left
		}
		// Without the place kept, a move refused by the app would lose the
		// pointer on both instances.
		var recorded error
		switch {
		case left == nil:
			// The drive above is unknown: nothing is kept.
			recorded = pointer.RecordMovedOutWithFolder(srcInst, f, "", srcToDstDirID)
		case *left == "":
			recorded = pointer.RecordMovedOutOfPersonalFolder(srcInst, f, srcToDstDirID)
		default:
			recorded = pointer.RecordMovedOutWithFolder(srcInst, f, *left, srcToDstDirID)
		}
		if recorded != nil {
			return recorded
		}
		newFileDoc, err := moveFileSameStackCore(srcInst, destInst, f, destParentID, true, origin, nil)
		if err != nil {
			return err
		}
		moved = append(moved, job.RecentsMovePair{OldID: f.DocID, NewID: newFileDoc.DocID})
		if left != nil && by != nil {
			if err := pointer.TellMovedAcross(destInst, srcInst.Domain, f, newFileDoc, *left, entered, enteredName, *by); err != nil {
				destInst.Logger().WithNamespace("pointer").Errorf("Cannot tell the move of %s: %s", newFileDoc.ID(), err)
			}
		}
	}

	// Delete source directory and its contents (including old versions) only if not copying
	if !copy {
		if err = deleteSourceDir(srcInst.VFS(), srcRoot); err != nil {
			return err
		}
		for oldID, newID := range srcToDstDirID {
			moved = append(moved, job.RecentsMovePair{OldID: oldID, NewID: newID})
		}
		pushRecentsMove(srcInst, destInst, sourceSharing, moved)
	}

	if destSharing != nil {
		destSharing.LoadDriveRootPathOnUse(destInst)
	}
	obj := files.NewDir(newRoot, destSharing)
	return jsonapi.Data(c, http.StatusCreated, obj, nil)
}

// destDriveOrigin returns the origin of what a move or a copy creates in a
// shared drive of this stack. The request stays on the instance of the caller,
// so the member comes from the drive of its owner. It returns nil for a
// destination outside a shared drive, and for a move or a copy without pointer
// whose member cannot be found, which then goes untold.
func destDriveOrigin(c echo.Context, destInst *instance.Instance, destSharing *sharing.Sharing) *capture.Origin {
	origin, err := driveOrigin(c, destInst, destSharing)
	if err != nil {
		destInst.Logger().WithNamespace("capture").
			Warnf("Cannot find who moves to the drive %s: %s", destSharing.SID, err)
	}
	return origin
}

// moveOrCopyOrigin is destDriveOrigin, except that a copy of pointers whose
// member cannot be found fails: told as made by the owner, the app would make
// the copy for the owner.
func moveOrCopyOrigin(c echo.Context, destInst *instance.Instance, destSharing *sharing.Sharing, copy bool, copied ...*vfs.FileDoc) (*capture.Origin, error) {
	if !copy || !slices.ContainsFunc(copied, func(f *vfs.FileDoc) bool { return f.Pointer != nil }) {
		return destDriveOrigin(c, destInst, destSharing), nil
	}
	return driveOrigin(c, destInst, destSharing)
}

func driveOrigin(c echo.Context, destInst *instance.Instance, destSharing *sharing.Sharing) (*capture.Origin, error) {
	if destSharing == nil {
		return nil, nil
	}
	origin := middlewares.OriginFromReq(c)
	if origin == nil || destSharing.Owner {
		return origin, nil
	}
	member, err := findDriveMember(destInst, destSharing)
	if err != nil {
		return nil, err
	}
	// The credentials are the ones of the member, whoever asks for the move.
	actor := capture.Actor{Anonymous: true}
	switch attribution, _ := middlewares.RequestAttribution(c); attribution {
	case middlewares.ActorOwner, middlewares.ActorNonPerson:
		actor = middlewares.CaptureActorFromMember(member)
		actor.Service = origin.Actor.Service
	}
	return &capture.Origin{
		Actor: actor,
		Via:   capture.Via{Type: capture.ViaSharing, ID: destSharing.SID},
	}, nil
}

// copyOriginOf is the origin of a copy asked by a person: the member in a
// shared drive, else who made the request. It is nil for a move.
func copyOriginOf(c echo.Context, copy bool, origin *capture.Origin) *capture.Origin {
	switch {
	case !copy:
		return nil
	case origin != nil:
		return origin
	}
	return middlewares.OriginFromReq(c)
}

// recordCreated gives the event of an item created in a shared drive, and
// nothing without an origin.
func recordCreated(inst *instance.Instance, origin *capture.Origin, item capture.Item) {
	if origin != nil {
		capture.Record(inst, capture.Event{Action: capture.Created, Item: item, Origin: *origin})
	}
}

// recordMoveToDrive gives the event of a move to another drive of the same
// instance, and nothing for a move inside a drive.
func recordMoveToDrive(c echo.Context, inst *instance.Instance, sourceSharing, destSharing *sharing.Sharing, item capture.Item) {
	if sourceSharing != nil && destSharing != nil && sourceSharing.SID == destSharing.SID {
		return
	}
	recordCreated(inst, destDriveOrigin(c, inst, destSharing), item)
}

// recordPointerMove gives the event of a pointer moved to another folder of
// the instance, or from another instance of the stack: its app learns the
// drive it left and the one it entered. Out of a drive, the person is the
// owner of the instance.
func recordPointerMove(c echo.Context, srcInst, inst *instance.Instance, destSharing *sharing.Sharing, before, after *vfs.FileDoc) {
	if !pointer.MovedToAnotherFolder(before, after, srcInst.Domain != inst.Domain) {
		return
	}
	origin := pointerMoveOrigin(c, inst, destSharing)
	if origin == nil {
		return
	}
	item := capture.FileItem(before)
	if srcInst.Domain != inst.Domain {
		item.Instance = srcInst.Domain
	}
	capture.Record(inst, capture.Event{Action: capture.Moved, Item: capture.FileItem(after), Before: &item, Origin: *origin})
}

// pointerMoveOrigin is who moves a pointer: the member in a shared drive, and
// out of a drive, the person who made the request.
func pointerMoveOrigin(c echo.Context, inst *instance.Instance, destSharing *sharing.Sharing) *capture.Origin {
	if destSharing != nil {
		return destDriveOrigin(c, inst, destSharing)
	}
	return middlewares.OriginFromReq(c)
}

// findDriveMember returns the member that holds the credentials of s, the copy
// of a drive on the instance of a recipient, as the owner of the drive knows
// them.
var findDriveMember = func(owner *instance.Instance, s *sharing.Sharing) (*sharing.Member, error) {
	ownerDrive, err := sharing.FindSharing(owner, s.SID)
	if err != nil {
		return nil, err
	}
	return ownerDrive.FindMemberByInteractCode(owner, s.Credentials[0].DriveToken)
}

// moveFileSameStackCore performs the actual file move between two instances on the same stack.
// It returns the newly created destination file document. copyOrigin is set
// for a copy asked by a person, never for the files of a folder moved: the
// copy of a pointer then waits for its own document, and is told with that
// origin when the drive gives none.
func moveFileSameStackCore(srcInst *instance.Instance, destInst *instance.Instance, srcFile *vfs.FileDoc, destDirID string, deleteSource bool, origin, copyOrigin *capture.Origin) (*vfs.FileDoc, error) {
	isNote := srcFile.Mime == consts.NoteMimeType
	if isNote {
		// The file may not have the last edits and the last title yet.
		err := note.Update(srcInst, srcFile.ID())
		if isInvalidNote(err) {
			isNote = false // copied as is, like any other file
		} else if err != nil {
			return nil, files.WrapVfsError(err)
		}
		if srcFile, err = srcInst.VFS().FileByID(srcFile.ID()); err != nil {
			return nil, files.WrapVfsError(err)
		}
	}
	newFileDoc, err := createFileDocFromSource(srcFile, destDirID)
	if err != nil {
		return nil, files.WrapVfsError(err)
	}
	// A pointer moved takes the identity of its document with it; a copy
	// waits for its own.
	var pending *vfs.Pointer
	if deleteSource && srcFile.Pointer != nil {
		newFileDoc.SetNewPointer(*srcFile.Pointer)
	} else if copyOrigin != nil {
		if pending = pointer.PendingCopy(srcFile); pending != nil {
			newFileDoc.SetNewPointer(*pending)
		}
	}
	// Check for name conflicts and resolve automatically
	oldName := newFileDoc.DocName
	uniqueName, err := ensureUniqueName(destInst.VFS(), destDirID, oldName, true)
	if err != nil {
		return nil, files.WrapVfsError(err)
	}
	if uniqueName != oldName {
		newFileDoc.DocName = uniqueName
		newFileDoc.ResetFullpath()
	}

	if isNote {
		// Opening a note needs its cozyMetadata.
		newFileDoc.CozyMetadata = vfs.NewCozyMetadata(destInst.PageURL("/", nil))
		err = note.CopyFileToInstance(srcInst, destInst, srcFile, newFileDoc)
		// The content is loaded before anything is written.
		isNote = !isInvalidNote(err)
		err = files.WrapVfsError(err)
	}
	if !isNote {
		err = copyFileContent(destInst.VFS(), newFileDoc, srcInst.VFS(), srcFile)
	}
	if err != nil {
		return nil, err
	}
	if deleteSource {
		if err := DestroySource(srcInst.VFS(), srcFile); err != nil {
			// The file stays where it was: a second one would take its
			// identity. A destroy can fail half done: the copy is then the
			// only one left.
			if !sourceIsWhole(srcInst.VFS(), srcFile) {
				return nil, err
			}
			if undo := destInst.VFS().DestroyFile(newFileDoc); undo != nil {
				destInst.Logger().WithNamespace("move").
					Errorf("Cannot destroy the copy %s of a file left in place: %s", newFileDoc.ID(), undo)
			}
			return nil, err
		}
	}
	if pending != nil && origin == nil {
		origin = copyOrigin
	}
	recordCreated(destInst, origin, capture.FileItem(newFileDoc))
	return newFileDoc, nil
}

// isInvalidNote tells if a note cannot be loaded because of its own data: it
// is then copied as is, like any other file.
func isInvalidNote(err error) bool {
	return errors.Is(err, note.ErrInvalidFile) || errors.Is(err, note.ErrInvalidSchema)
}

func moveFileSameStack(c echo.Context, srcInst *instance.Instance, destInst *instance.Instance, fileID string, dirID string, sourceSharing, destSharing *sharing.Sharing, copy bool) error {
	srcFile, err := srcInst.VFS().FileByID(fileID)
	if err != nil {
		return files.WrapVfsError(err)
	}

	// When moving (not copying) within the same instance, use a metadata-only
	// update via ModifyFileMetadata.
	if srcInst.Domain == destInst.Domain && !copy {
		patch, err := buildMovePatch(srcInst.VFS(), dirID, srcFile.DocName, true)
		if err != nil {
			return err
		}
		files.UpdateFileCozyMetadata(c, srcFile, false)
		newFile, err := vfs.ModifyFileMetadata(srcInst.VFS(), srcFile, patch)
		if err != nil {
			return files.WrapVfsError(err)
		}
		if destSharing != nil {
			destSharing.LoadDriveRootPathOnUse(destInst)
		}
		recordMoveToDrive(c, destInst, sourceSharing, destSharing, capture.FileItem(newFile))
		recordPointerMove(c, srcInst, destInst, destSharing, srcFile, newFile)
		obj := files.NewFile(newFile, destInst, destSharing)
		return jsonapi.Data(c, http.StatusCreated, obj, nil)
	}
	deleteSource := !copy
	origin, err := moveOrCopyOrigin(c, destInst, destSharing, copy, srcFile)
	if err != nil {
		return jsonapi.InternalServerError(err)
	}
	// Without the folder kept, a move refused by the app would lose the
	// pointer on both instances. A pointer moved with its folder keeps the
	// drive it left instead (moveDirSameStack).
	if deleteSource {
		if err := pointer.RecordMovedOut(srcInst, srcFile); err != nil {
			return err
		}
	}
	newFileDoc, err := moveFileSameStackCore(srcInst, destInst, srcFile, dirID, deleteSource, origin, copyOriginOf(c, copy, origin))
	if err != nil {
		return err
	}
	if deleteSource {
		pushRecentsMove(srcInst, destInst, sourceSharing, []job.RecentsMovePair{{OldID: fileID, NewID: newFileDoc.DocID}})
		recordPointerMove(c, srcInst, destInst, destSharing, srcFile, newFileDoc)
	}
	if destSharing != nil {
		destSharing.LoadDriveRootPathOnUse(destInst)
	}
	obj := files.NewFile(newFileDoc, destInst, destSharing)
	return jsonapi.Data(c, http.StatusCreated, obj, nil)
}

func moveFileFromSharedDrive(c echo.Context, inst *instance.Instance, sourceInstanceURL string, fileID string,
	dirID string, s *sharing.Sharing, copy bool) error {
	deleteSource := !copy
	newFileDoc, err := moveFileFromSharedDriveCore(inst, sourceInstanceURL, fileID, dirID, s, deleteSource)
	if err != nil {
		return err
	}
	obj := files.NewFile(newFileDoc, inst, nil)
	return jsonapi.Data(c, http.StatusCreated, obj, nil)
}

// moveFileFromSharedDriveCore performs the actual file move from a remote shared drive
// to the local instance. It returns the created destination file document.
func moveFileFromSharedDriveCore(inst *instance.Instance, sourceInstanceURL string, fileID string,
	dirID string, s *sharing.Sharing, delete bool) (*vfs.FileDoc, error) {
	destDir, err := inst.VFS().DirByID(dirID)
	if err != nil {
		return nil, files.WrapVfsError(err)
	}
	u, err := url.Parse(sourceInstanceURL)
	if err != nil {
		return nil, files.WrapVfsError(err)
	}

	bearer, err := extractBearerToken(s)
	if err != nil {
		return nil, err
	}
	srcClient := client.NewFilesClient(NewRemoteClient(u, bearer), s.ID())

	srcFile, err := srcClient.GetFileByID(fileID)
	if err != nil {
		return nil, wrapRemoteErr(inst, err, "could not read source file on the remote stack")
	}

	newFileDoc, err := createFileDocFromRemoteFile(srcFile, destDir.DocID)
	if err != nil {
		return nil, files.WrapVfsError(err)
	}

	// Check for name conflicts and resolve automatically
	oldName := newFileDoc.DocName
	uniqueName, err := ensureUniqueName(inst.VFS(), dirID, oldName, true)
	if err != nil {
		return nil, files.WrapVfsError(err)
	}
	if uniqueName != oldName {
		newFileDoc.DocName = uniqueName
		newFileDoc.ResetFullpath()
	}

	rc, err := srcClient.DownloadByID(fileID)
	if err != nil {
		return nil, wrapRemoteErr(inst, err, "could not download source file on the remote stack")
	}
	defer rc.Close()

	if srcFile.Attrs.Mime == consts.NoteMimeType {
		// A note is rebuilt from its file, as an upload does: a copy of the
		// bytes has no note metadata and does not open.
		newFileDoc.CozyMetadata = vfs.NewCozyMetadata(inst.PageURL("/", nil))
		if err := note.ImportFile(inst, newFileDoc, nil, rc); err != nil {
			return nil, files.WrapVfsError(err)
		}
	} else {
		fd, err := inst.VFS().CreateFile(newFileDoc, nil)
		if err != nil {
			return nil, files.WrapVfsError(err)
		}
		if _, err := io.Copy(fd, rc); err != nil {
			// Best-effort close to avoid leaking descriptors on error paths
			_ = fd.Close()
			return nil, files.WrapVfsError(err)
		}
		if err := fd.Close(); err != nil {
			return nil, err
		}
	}
	if delete {
		// fail-after-copy: the destination copy is already in place, so a
		// failed source delete reports an error but leaves the copy (a retry
		// creates a suffixed duplicate).
		if err := srcClient.PermanentDeleteByID(fileID); err != nil {
			return nil, wrapRemoteErr(inst, err, "could not delete source file on the remote stack")
		}
	}
	return newFileDoc, nil
}

func moveDirFromSharedDrive(c echo.Context, inst *instance.Instance, sourceInstanceURL string, sourceDirID string,
	targetDirID string, s *sharing.Sharing, copy bool) error {
	_, err := inst.VFS().DirByID(targetDirID)
	if err != nil {
		return files.WrapVfsError(err)
	}
	u, err := url.Parse(sourceInstanceURL)
	if err != nil {
		return files.WrapVfsError(err)
	}

	bearer, err := extractBearerToken(s)
	if err != nil {
		return err
	}
	srcClient := client.NewFilesClient(NewRemoteClient(u, bearer), s.ID())

	// Get the remote directory structure
	dirs, filesToMove, err := remoteContentToMove(srcClient, sourceDirID)
	if err != nil {
		return wrapRemoteErr(inst, err, "could not read source directory on the remote stack")
	}

	// Map from source dirID to destination dirID
	srcToDstDirID := make(map[string]string)

	// Create all directories in a single pass, top-down order
	for i, d := range dirs {
		var parentDestID string
		if i == 0 {
			parentDestID = targetDirID
		} else {
			var ok bool
			parentDestID, ok = srcToDstDirID[d.Attrs.DirID]
			if !ok {
				return files.WrapVfsError(errors.New("parent directory mapping missing while creating destination directory"))
			}
		}
		// Check for name conflicts and resolve automatically
		dirName, err := ensureUniqueName(inst.VFS(), parentDestID, d.Attrs.Name, false)
		if err != nil {
			return files.WrapVfsError(err)
		}

		newDir, err := vfs.NewDirDoc(inst.VFS(), dirName, parentDestID, d.Attrs.Tags)
		if err != nil {
			return files.WrapVfsError(err)
		}
		if err := createLocalDir(inst.VFS(), newDir); err != nil {
			return files.WrapVfsError(err)
		}
		srcToDstDirID[d.ID] = newDir.DocID
	}

	// Copy files and delete sources
	for _, f := range filesToMove {
		destParentID, ok := srcToDstDirID[f.Attrs.DirID]
		if !ok {
			return files.WrapVfsError(errors.New("destination parent directory not found while moving file"))
		}
		// Reuse single-file move core to handle copy + conflicts + deletion
		if _, err := moveFileFromSharedDriveCore(inst, sourceInstanceURL, f.ID, destParentID, s, false); err != nil {
			return err
		}
	}

	// Delete source directories bottom-up (reverse order) only if not copying
	if !copy {
		// fail-after-copy: the destination tree is already in place, so a
		// failed source delete reports an error but leaves it (a retry
		// creates suffixed duplicates).
		if err := srcClient.PermanentDeleteByID(sourceDirID); err != nil {
			return wrapRemoteErr(inst, err, "could not delete source directory on the remote stack")
		}
	}

	// Get the created root directory for the response
	newRoot, err := inst.VFS().DirByID(srcToDstDirID[sourceDirID])
	if err != nil {
		return files.WrapVfsError(err)
	}

	obj := files.NewDir(newRoot, nil)
	return jsonapi.Data(c, http.StatusCreated, obj, nil)
}

// Local → Shared-drive moves
func moveDirToSharedDrive(c echo.Context, srcInst *instance.Instance,
	sourceDirID string, destDirID string, s *sharing.Sharing, copy bool) error {
	srcRoot, err := srcInst.VFS().DirByID(sourceDirID)
	if err != nil {
		return files.WrapVfsError(err)
	}
	dstClient, err := NewSharedDriveClient(c, s)
	if err != nil {
		return err
	}

	dirs, filesToMove, err := planLocalTree(srcInst.VFS(), srcRoot, destDirID)
	if err != nil {
		return files.WrapVfsError(err)
	}

	// Map from source dirID to destination dirID
	srcToDstDirID := make(map[string]string)

	// Create all directories in a single pass, top-down order
	for i, d := range dirs {
		var parentDestID string
		if i == 0 {
			parentDestID = destDirID
		} else {
			var ok bool
			parentDestID, ok = srcToDstDirID[d.DirID]
			if !ok {
				return files.WrapVfsError(errors.New("parent directory mapping missing while creating destination directory"))
			}
		}
		dstDir, err := dstClient.GetDirByID(parentDestID)
		if err != nil {
			return wrapRemoteErr(srcInst, err, "could not read destination directory on the remote stack")
		}
		newID, err := ensureRemoteChildDir(dstClient, dstDir, d.DocName)
		if err != nil {
			return wrapRemoteErr(srcInst, err, "could not create directory on the remote stack")
		}
		srcToDstDirID[d.DocID] = newID
	}

	// Copy files and delete sources
	for _, f := range filesToMove {
		destParentID, ok := srcToDstDirID[f.DirID]
		if !ok {
			return files.WrapVfsError(errors.New("destination parent directory not found while moving file"))
		}
		// When moving a directory we copy files but do not delete sources here
		if _, err := moveFileToSharedDriveCore(dstClient, srcInst, destParentID, f.DocID, false); err != nil {
			return files.WrapVfsError(err)
		}
	}

	// Delete source directory and its contents (including old versions) only if not copying
	if !copy {
		if err = deleteSourceDir(srcInst.VFS(), srcRoot); err != nil {
			return err
		}
	}

	dstDir, err := dstClient.GetDirByID(destDirID)
	if err != nil {
		return wrapRemoteErr(srcInst, err, "could not read destination directory on the remote stack")
	}
	movedDir, err := dstClient.GetDirByPath(dstDir.Attrs.Fullpath + "/" + srcRoot.DocName)
	if err != nil {
		return wrapRemoteErr(srcInst, err, "could not read moved directory on the remote stack")
	}

	return respondRemoteUploadDir(c, movedDir, s.ID())
}

func moveFileToSharedDrive(c echo.Context, inst *instance.Instance,
	targetDirID string, sourceFileID string, s *sharing.Sharing, copy bool) error {
	dstClient, err := NewSharedDriveClient(c, s)
	if err != nil {
		return err
	}
	deleteSource := !copy
	uploaded, err := moveFileToSharedDriveCore(dstClient, inst, targetDirID, sourceFileID, deleteSource)
	if err != nil {
		return err
	}
	return respondRemoteUpload(c, uploaded, s.ID())
}

func moveFileToSharedDriveCore(dstClient *client.FilesClient, inst *instance.Instance,
	targetDirID string, sourceFileID string, delete bool) (*client.File, error) {
	localSrcFile, err := inst.VFS().FileByID(sourceFileID)
	if err != nil {
		return nil, files.WrapVfsError(err)
	}

	srcHandle, err := inst.VFS().OpenFile(localSrcFile)
	if err != nil {
		return nil, files.WrapVfsError(err)
	}
	defer srcHandle.Close()

	// Optimistic upload with conflict retry
	dstParent, err := dstClient.GetDirByID(targetDirID)
	if err != nil {
		return nil, wrapRemoteErr(inst, err, "could not read destination directory on the remote stack")
	}
	uploaded, err := uploadWithConflictRetry(dstClient, dstParent.Attrs.Fullpath, targetDirID, localSrcFile.DocName, localSrcFile.MD5Sum, srcHandle, localSrcFile.Mime, localSrcFile.ByteSize)
	if err != nil {
		return nil, wrapRemoteErr(inst, err, "could not upload file to the remote stack")
	}

	if delete {
		if err := deleteSourceFile(inst.VFS(), localSrcFile); err != nil {
			return nil, err
		}
	}

	return uploaded, nil
}

func remoteContentToMove(remoteClient *client.FilesClient, dirID string) ([]*client.DirOrFile, []*client.DirOrFile, error) {
	var dirs []*client.DirOrFile
	var filesToMove []*client.DirOrFile

	// Get the root directory first
	rootDir, err := remoteClient.GetDirByID(dirID)
	if err != nil {
		return nil, nil, err
	}

	// Add the root directory first to ensure it's created before subdirectories
	rootDoc := &client.DirOrFile{ID: rootDir.ID, Rev: rootDir.Rev}
	rootDoc.Attrs.Type = "directory"
	rootDoc.Attrs.Name = rootDir.Attrs.Name
	rootDoc.Attrs.DirID = rootDir.Attrs.DirID
	rootDoc.Attrs.CreatedAt = rootDir.Attrs.CreatedAt
	rootDoc.Attrs.UpdatedAt = rootDir.Attrs.UpdatedAt
	rootDoc.Attrs.Tags = rootDir.Attrs.Tags
	rootDoc.Attrs.Metadata = rootDir.Attrs.Metadata
	dirs = append(dirs, rootDoc)

	// Walk through the remote directory recursively
	err = remoteClient.WalkByPath(rootDir.Attrs.Fullpath, func(name string, doc *client.DirOrFile, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}

		// Skip the root directory itself as it's already added
		if doc.ID == rootDir.ID {
			return nil
		}

		if doc.Attrs.Type == "directory" {
			dirs = append(dirs, doc)
		} else if doc.Attrs.Type == "file" {
			filesToMove = append(filesToMove, doc)
		}

		return nil
	})

	if err != nil {
		return nil, nil, err
	}

	return dirs, filesToMove, nil
}

func moveDirBetweenSharedDrives(c echo.Context, sourceInstanceURL, sourceDirID string, sourceSharing *sharing.Sharing, destInstanceURL, dirID string, destSharing *sharing.Sharing, copy bool) error {
	inst := middlewares.GetInstance(c)

	// Build remote clients for source and destination
	sourceURL, err := url.Parse(sourceInstanceURL)
	if err != nil {
		return files.WrapVfsError(err)
	}
	sourceBearer, err := extractBearerToken(sourceSharing)
	if err != nil {
		return err
	}
	sourceClient := client.NewFilesClient(NewRemoteClient(sourceURL, sourceBearer), sourceSharing.ID())

	destURL, err := url.Parse(destInstanceURL)
	if err != nil {
		return files.WrapVfsError(err)
	}
	destBearer, err := extractBearerToken(destSharing)
	if err != nil {
		return err
	}
	destClient := client.NewFilesClient(newDestClient(c, destURL, destBearer), destSharing.ID())

	// Get the remote directory structure to move
	dirs, filesToMove, err := remoteContentToMove(sourceClient, sourceDirID)
	if err != nil {
		return wrapRemoteErr(inst, err, "could not read source directory on the remote stack")
	}

	// Map from source dirID to destination dirID
	srcToDstDirID := make(map[string]string)

	// Create all directories in destination, top-down
	for i, d := range dirs {
		var parentDestID string
		if i == 0 {
			parentDestID = dirID
		} else {
			var ok bool
			parentDestID, ok = srcToDstDirID[d.Attrs.DirID]
			if !ok {
				return files.WrapVfsError(errors.New("parent directory mapping missing while creating destination directory"))
			}
		}

		// Resolve parent path then create the directory remotely
		dstParent, err := destClient.GetDirByID(parentDestID)
		if err != nil {
			return wrapRemoteErr(inst, err, "could not read destination directory on the remote stack")
		}
		newID, err := ensureRemoteChildDir(destClient, dstParent, d.Attrs.Name)
		if err != nil {
			return wrapRemoteErr(inst, err, "could not create directory on the remote stack")
		}
		srcToDstDirID[d.ID] = newID
	}

	// Copy files from source remote to destination remote, then delete on source
	for _, f := range filesToMove {
		destParentID, ok := srcToDstDirID[f.Attrs.DirID]
		if !ok {
			return files.WrapVfsError(errors.New("destination parent directory not found while moving file"))
		}

		// Fetch source file metadata and content
		srcFile, err := sourceClient.GetFileByID(f.ID)
		if err != nil {
			return wrapRemoteErr(inst, err, "could not read source file on the remote stack")
		}
		srcReader, err := sourceClient.DownloadByID(f.ID)
		if err != nil {
			return wrapRemoteErr(inst, err, "could not download source file on the remote stack")
		}
		defer srcReader.Close()
		// Optimistic upload with conflict retry
		dstParent, err := destClient.GetDirByID(destParentID)
		if err != nil {
			return wrapRemoteErr(inst, err, "could not read destination directory on the remote stack")
		}
		_, err = uploadWithConflictRetry(destClient, dstParent.Attrs.Fullpath, destParentID, srcFile.Attrs.Name, srcFile.Attrs.MD5Sum, srcReader, srcFile.Attrs.Mime, srcFile.Attrs.Size)
		if err != nil {
			return wrapRemoteErr(inst, err, "could not upload file to the remote stack")
		}
	}

	// Delete source directory (remote) after files are moved only if not
	// copying. The delete is recursive: per-file deletions during the copy
	// loop would only risk aborting it midway on a transient error.
	if !copy {
		// fail-after-copy: the destination tree is already in place, so a
		// failed source delete reports an error but leaves it (a retry
		// creates suffixed duplicates).
		if err := sourceClient.PermanentDeleteByID(sourceDirID); err != nil {
			return wrapRemoteErr(inst, err, "could not delete source directory on the remote stack")
		}
	}

	// Respond with the created root directory on destination
	newRootID := srcToDstDirID[sourceDirID]
	dstRootDir, err := destClient.GetDirByID(newRootID)
	if err != nil {
		return wrapRemoteErr(inst, err, "could not read created directory on the remote stack")
	}
	return respondRemoteUploadDir(c, dstRootDir, destSharing.ID())
}

func moveFileBetweenSharedDrives(c echo.Context, sourceInstanceURL, fileID string, sourceSharing *sharing.Sharing, destInstanceURL, destDirID string, destSharing *sharing.Sharing, copy bool) error {
	inst := middlewares.GetInstance(c)
	sourceURL, err := url.Parse(sourceInstanceURL)
	if err != nil {
		return files.WrapVfsError(err)
	}
	sourceBearer, err := extractBearerToken(sourceSharing)
	if err != nil {
		return err
	}
	sourceClient := client.NewFilesClient(NewRemoteClient(sourceURL, sourceBearer), sourceSharing.ID())

	destURL, err := url.Parse(destInstanceURL)
	if err != nil {
		return files.WrapVfsError(err)
	}
	destBearer, err := extractBearerToken(destSharing)
	if err != nil {
		return err
	}
	destClient := client.NewFilesClient(newDestClient(c, destURL, destBearer), destSharing.ID())

	srcFile, err := sourceClient.GetFileByID(fileID)
	if err != nil {
		return wrapRemoteErr(inst, err, "could not read source file on the remote stack")
	}
	srcReader, err := sourceClient.DownloadByID(fileID)
	if err != nil {
		return wrapRemoteErr(inst, err, "could not download source file on the remote stack")
	}
	defer srcReader.Close()

	// Resolve destination parent fullpath for conflict checks
	dstParent, err := destClient.GetDirByID(destDirID)
	if err != nil {
		return wrapRemoteErr(inst, err, "could not read destination directory on the remote stack")
	}
	uniqueName, err := ensureRemoteUniqueChildName(destClient, dstParent.Attrs.Fullpath, srcFile.Attrs.Name, true)
	if err != nil {
		return wrapRemoteErr(inst, err, "could not resolve name conflict on the remote stack")
	}
	uploaded, err := destClient.Upload(&client.Upload{
		Name:          uniqueName,
		DirID:         destDirID,
		ContentMD5:    srcFile.Attrs.MD5Sum,
		Contents:      srcReader,
		ContentType:   srcFile.Attrs.Mime,
		ContentLength: srcFile.Attrs.Size,
	})
	if err != nil {
		return wrapRemoteErr(inst, err, "could not upload file to the remote stack")
	}

	if !copy {
		// fail-after-copy: the destination copy is already in place, so a
		// failed source delete reports an error but leaves the copy (a retry
		// creates a suffixed duplicate).
		if err := sourceClient.PermanentDeleteByID(fileID); err != nil {
			return wrapRemoteErr(inst, err, "could not delete source file on the remote stack")
		}
	}

	return respondRemoteUpload(c, uploaded, destSharing.ID())
}

// LocalInstanceFromURL allows tests to replace same-stack detection.
var LocalInstanceFromURL = sharing.LocalInstanceFromURL

func validateInstanceURL(rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return jsonapi.BadRequest(errors.New("invalid instance URL"))
	}
	return nil
}

// NewRemoteClient allows tests to inject custom client behavior for cross-stack operations.
var NewRemoteClient = func(u *url.URL, bearerToken string) *client.Client {
	c := &client.Client{
		Scheme: u.Scheme,
		Addr:   u.Host,
		Domain: u.Hostname(),
	}
	if bearerToken != "" {
		c.Authorizer = &request.BearerAuthorizer{Token: bearerToken}
	}
	return c
}

// newDestClient gives the client for the stack of the drive that receives a move
// or a copy, which cannot tell who asks for it from the drive token.
func newDestClient(c echo.Context, u *url.URL, bearerToken string) *client.Client {
	actor, _ := middlewares.RequestAttribution(c)
	remote := NewRemoteClient(u, bearerToken)
	remote.Headers = request.Headers{middlewares.DriveActorHeader: string(actor)}
	return remote
}

var NewSharedDriveClient = func(c echo.Context, s *sharing.Sharing) (*client.FilesClient, error) {
	if len(s.Members) == 0 || s.Members[0].Instance == "" {
		return nil, jsonapi.Forbidden(errors.New("invalid sharing: missing member instance"))
	}
	destURL, err := url.Parse(s.Members[0].Instance)
	if err != nil {
		return nil, files.WrapVfsError(err)
	}
	bearer, err := extractBearerToken(s)
	if err != nil {
		return nil, files.WrapVfsError(err)
	}
	return client.NewFilesClient(newDestClient(c, destURL, bearer), s.ID()), nil
}

// respondRemoteUpload returns a minimal JSONAPI-like response for a file created
// via remote upload (cross-stack path), matching existing attributes used by clients.
func respondRemoteUpload(c echo.Context, uploaded *client.File, driveId string) error {
	c.Response().Header().Set("Content-Type", jsonAPIContentType)
	attrs := map[string]interface{}{
		"name":       uploaded.Attrs.Name,
		"dir_id":     uploaded.Attrs.DirID,
		"type":       uploaded.Attrs.Type,
		"size":       uploaded.Attrs.Size,
		"mime":       uploaded.Attrs.Mime,
		"class":      uploaded.Attrs.Class,
		"executable": uploaded.Attrs.Executable,
		"tags":       uploaded.Attrs.Tags,
	}
	if driveId != "" {
		attrs["driveId"] = driveId
	}
	return c.JSON(http.StatusCreated, map[string]interface{}{
		"data": map[string]interface{}{
			"type":       consts.Files,
			"id":         uploaded.ID,
			"attributes": attrs,
		},
	})
}

func respondRemoteUploadDir(c echo.Context, uploaded *client.Dir, driveId string) error {
	c.Response().Header().Set("Content-Type", jsonAPIContentType)
	attrs := map[string]interface{}{
		"name":   uploaded.Attrs.Name,
		"dir_id": uploaded.Attrs.DirID,
		"type":   uploaded.Attrs.Type,
		"tags":   uploaded.Attrs.Tags,
	}
	if driveId != "" {
		attrs["driveId"] = driveId
	}
	return c.JSON(http.StatusCreated, map[string]interface{}{
		"data": map[string]interface{}{
			"type":       consts.Files,
			"id":         uploaded.ID,
			"attributes": attrs,
		},
	})
}

// Helpers to build new file docs and copy/delete content
func createFileDocFromSource(srcFile *vfs.FileDoc, targetDirID string) (*vfs.FileDoc, error) {
	doc, err := vfs.NewFileDoc(
		srcFile.DocName,
		targetDirID,
		srcFile.ByteSize,
		srcFile.MD5Sum,
		srcFile.Mime,
		srcFile.Class,
		time.Now(),
		srcFile.Executable,
		false,
		false,
		srcFile.Tags,
	)
	if err != nil {
		return nil, err
	}
	doc.Metadata = srcFile.Metadata.RemoveCertifiedMetadata()
	return doc, nil
}

func createFileDocFromRemoteFile(remoteFile *client.File, targetDirID string) (*vfs.FileDoc, error) {
	return vfs.NewFileDoc(
		remoteFile.Attrs.Name,
		targetDirID,
		remoteFile.Attrs.Size,
		remoteFile.Attrs.MD5Sum,
		remoteFile.Attrs.Mime,
		remoteFile.Attrs.Class,
		time.Now(),
		remoteFile.Attrs.Executable,
		false,
		remoteFile.Attrs.Encrypted,
		remoteFile.Attrs.Tags,
	)
}

func copyFileContent(destVFS vfs.VFS, newFileDoc *vfs.FileDoc, srcVFS vfs.VFS, srcFile *vfs.FileDoc) error {
	if err := destVFS.CopyFileFromOtherFS(newFileDoc, nil, srcVFS, srcFile); err != nil {
		return files.WrapVfsError(err)
	}
	return nil
}

// DestroySource allows tests to make the destruction of a moved file fail.
var DestroySource = deleteSourceFile

// sourceIsWhole tells if the file is still there with its content.
func sourceIsWhole(fs vfs.VFS, file *vfs.FileDoc) bool {
	doc, err := fs.FileByID(file.ID())
	if err != nil {
		return false
	}
	f, err := fs.OpenFile(doc)
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}

func deleteSourceFile(srcVFS vfs.VFS, srcFile *vfs.FileDoc) error {
	if err := srcVFS.DestroyFile(srcFile); err != nil {
		return files.WrapVfsError(err)
	}
	return nil
}

func deleteSourceDir(srcVFS vfs.VFS, srcRoot *vfs.DirDoc) error {
	if err := srcVFS.DestroyDirAndContent(srcRoot, srcVFS.EnsureErased); err != nil {
		return files.WrapVfsError(err)
	}
	return nil
}

// buildMovePatch creates a DocPatch for a metadata-only move to destDirID,
// resolving name conflicts automatically. isFile controls the conflict naming strategy.
func buildMovePatch(fs vfs.VFS, destDirID, currentName string, isFile bool) (*vfs.DocPatch, error) {
	uniqueName, err := ensureUniqueName(fs, destDirID, currentName, isFile)
	if err != nil {
		return nil, files.WrapVfsError(err)
	}
	patch := &vfs.DocPatch{DirID: &destDirID}
	if uniqueName != currentName {
		patch.Name = &uniqueName
	}
	return patch, nil
}

// ensureUniqueName ensures a child name under parentDirID is unique by checking the
// indexer and applying vfs.ConflictName when needed. isFile controls the conflict
// naming strategy on files vs directories.
func ensureUniqueName(v vfs.VFS, parentDirID, name string, isFile bool) (string, error) {
	exists, err := v.GetIndexer().DirChildExists(parentDirID, name)
	if err != nil {
		return "", err
	}
	if !exists {
		return name, nil
	}
	return vfs.ConflictName(v, parentDirID, name, isFile), nil
}

// createLocalDir wraps VFS CreateDir to keep calling sites concise and consistent.
func createLocalDir(v vfs.VFS, newDir *vfs.DirDoc) error {
	if err := v.CreateDir(newDir); err != nil {
		return err
	}
	return nil
}

// ensureRemoteChildDir creates (or reuses) a child dir under the given parent remote dir.
// It tries MkdirByID first, falling back to GetDirByPath if it already exists.
func ensureRemoteChildDir(c *client.FilesClient, parent *client.Dir, name string) (string, error) {
	newDir, err := c.MkdirByID(parent.ID, name)
	if err == nil {
		return newDir.ID, nil
	}
	// If the directory already exists, compute a unique name and create it
	uniqueName, e2 := ensureRemoteUniqueChildName(c, parent.Attrs.Fullpath, name, false)
	if e2 != nil {
		return "", err
	}
	uniquePath := parent.Attrs.Fullpath + "/" + uniqueName
	newDir, e3 := c.MkdirByID(parent.ID, uniqueName)
	if e3 == nil {
		return newDir.ID, nil
	}
	// As a last resort, try to fetch it by path (in case of a race)
	existing, e4 := c.GetDirByPath(uniquePath)
	if e4 != nil {
		return "", err
	}
	return existing.ID, nil
}

// ensureRemoteUniqueChildName returns a name that does not exist under the given
// parent fullpath on the remote instance. For files, the numeric suffix is added
// before the file extension (e.g., "name (2).txt"). For directories, it is
// appended at the end (e.g., "name (2)").
func ensureRemoteUniqueChildName(c *client.FilesClient, parentFullpath, name string, isFile bool) (string, error) {
	candidate := name
	// quick existence check
	if _, err := c.GetDirOrFileByPath(parentFullpath + "/" + candidate); err != nil {
		// Not found: use original name
		return candidate, nil
	}

	// Build base name and extension for files
	base := name
	ext := ""
	if isFile {
		if idx := strings.LastIndex(name, "."); idx > 0 {
			base = name[:idx]
			ext = name[idx:]
		}
	}

	// Try with incrementing suffixes starting at 2
	for i := 2; i < 10000; i++ { // large safety cap
		if isFile {
			candidate = base + " (" + strconv.Itoa(i) + ")" + ext
		} else {
			candidate = base + " (" + strconv.Itoa(i) + ")"
		}
		if _, err := c.GetDirOrFileByPath(parentFullpath + "/" + candidate); err != nil {
			return candidate, nil
		}
	}
	return "", files.WrapVfsError(errors.New("could not find unique name on remote"))
}

// uploadWithConflictRetry attempts an upload with the provided name first; if the
// server responds with a 409/Conflict, it retries with an auto-generated unique
// name under parentFullpath. Returns the created file metadata.
func uploadWithConflictRetry(c *client.FilesClient, parentFullpath, dirID, name string, md5sum []byte, contents io.Reader, contentType string, contentLength int64) (*client.File, error) {
	// First, optimistic attempt with original name
	f, err := c.Upload(&client.Upload{
		Name:          name,
		DirID:         dirID,
		ContentMD5:    md5sum,
		Contents:      contents,
		ContentType:   contentType,
		ContentLength: contentLength,
	})
	if err == nil {
		return f, nil
	}
	// If it's not an HTTP 409/Conflict error, just return it
	if reqErr, ok := err.(*request.Error); !ok || reqErr.Title != http.StatusText(http.StatusConflict) {
		return nil, err
	}
	// Compute a unique name and retry once
	uniqueName, uerr := ensureRemoteUniqueChildName(c, parentFullpath, name, true)
	if uerr != nil {
		return nil, uerr
	}
	return c.Upload(&client.Upload{
		Name:          uniqueName,
		DirID:         dirID,
		ContentMD5:    md5sum,
		Contents:      contents,
		ContentType:   contentType,
		ContentLength: contentLength,
	})
}

// planLocalTree builds a flat list of directories and files to move starting at srcRoot.
// The first directory entry is the root. Parent mapping is derived from DirID on docs.
func planLocalTree(v vfs.VFS, srcRoot *vfs.DirDoc, _ string) ([]*vfs.DirDoc, []*vfs.FileDoc, error) {
	var dirs []*vfs.DirDoc
	var filesToMove []*vfs.FileDoc
	dirs = append(dirs, srcRoot)
	if err := vfs.WalkAlreadyLocked(v, srcRoot, func(_ string, d *vfs.DirDoc, f *vfs.FileDoc, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if f != nil {
			filesToMove = append(filesToMove, f)
			return nil
		}
		if d != nil && d.DocID != srcRoot.DocID {
			dirs = append(dirs, d)
		}
		return nil
	}); err != nil {
		return nil, nil, err
	}
	return dirs, filesToMove, nil
}

func extractBearerToken(s *sharing.Sharing) (string, error) {
	if len(s.Credentials) == 0 {
		return "", jsonapi.Forbidden(errors.New("no credentials"))
	}
	return s.Credentials[0].DriveToken, nil
}

// pushRecentsMove pushes, on the instance of the source owner, the jobs that
// move the personal recents rows of the items of a move to the drive of another
// owner of the same stack under their new IDs.
//
// It is best-effort: a failure is logged but does not fail the move, which has
// already happened. The rows are then deleted by the propagation of the
// deletion of the originals, as they are when it runs before these jobs.
func pushRecentsMove(srcInst, destInst *instance.Instance, sourceSharing *sharing.Sharing, pairs []job.RecentsMovePair) {
	if srcInst.Domain == destInst.Domain {
		return
	}
	move := job.RecentsMoveMessage{DestOwnerDomain: destInst.Domain}
	if sourceSharing != nil {
		move.SourceDriveID = sourceSharing.SID
	}
	log := srcInst.Logger().WithNamespace("move")
	for batch := range slices.Chunk(pairs, job.RecentsMoveBatchSize) {
		move.Pairs = batch
		msg, err := job.NewMessage(&move)
		if err != nil {
			log.Warnf("recents move: cannot serialize the message: %s", err)
			continue
		}
		req := &job.JobRequest{WorkerType: job.RecentsMoveWorker, Message: msg}
		if _, err := job.System().PushJob(srcInst, req); err != nil {
			log.Warnf("recents move: cannot push the job: %s", err)
		}
	}
}
