// Package office is for interactions with an OnlyOffice server to allow users
// to view/edit their office documents online.
package office

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"strings"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/crypto"
	"github.com/cozy/cozy-stack/pkg/metadata"

	jwt "github.com/golang-jwt/jwt/v5"
)

// Status list is described on https://api.onlyoffice.com/editors/callback#status
const (
	// StatusReadyForSaving is used when the file should be saved after being
	// edited.
	StatusReadyForSaving = 2
	// StatusClosedWithoutChanges is used when the last person has closed the
	// document without changing it.
	StatusClosedWithoutChanges = 4
	// StatusForceSaveRequested is used when the file has been modified and
	// should be saved, even if the document is still opened and can be edited
	// by users.
	StatusForceSaveRequested = 6
)

// OOSlug is the slug for uploadedBy field of the CozyMetadata when a file has
// been modified in the online OnlyOffice.
const OOSlug = "onlyoffice-server"

// CallbackParameters is a struct for the parameters sent by the document
// server to the stack.
// Cf https://api.onlyoffice.com/editors/callback
type CallbackParameters struct {
	Key    string `json:"key"`
	Status int    `json:"status"`
	URL    string `json:"url"`
	Token  string `json:"-"` // From the Authorization header
}

var docserverClient = &http.Client{
	Timeout: 60 * time.Second,
}

// The registered claims make the parser refuse an expired callback (OnlyOffice
// signs its outbox tokens with an exp), so a captured one cannot be replayed.
type callbackClaims struct {
	jwt.RegisteredClaims
	Payload struct {
		Key    string `json:"key"`
		Status int    `json:"status"`
		URL    string `json:"url"`
	} `json:"payload"`
}

// Callback will manage the callback from the document server.
func Callback(inst *instance.Instance, params CallbackParameters) error {
	cfg := GetConfig(inst.ContextName)
	if err := checkToken(cfg, params); err != nil {
		return err
	}

	switch params.Status {
	case StatusReadyForSaving:
		return finalSaveFile(inst, params.Key, params.URL)
	case StatusForceSaveRequested:
		return forceSaveFile(inst, params.Key, params.URL)
	case StatusClosedWithoutChanges:
		// The session stays, for someone who opens the document meanwhile.
		if err := GetStore().RemoveEditors(inst, params.Key); err != nil {
			inst.Logger().WithNamespace("office").
				Warnf("Cannot forget the editors of the office session %s: %s", params.Key, err)
		}
		return nil
	default:
		return nil
	}
}

func checkToken(cfg *config.Office, params CallbackParameters) error {
	if cfg == nil || cfg.OutboxSecret == "" {
		return ErrNoServer
	}

	var claims callbackClaims
	err := crypto.ParseJWT(params.Token, func(token *jwt.Token) (interface{}, error) {
		if token.Method != jwt.SigningMethodHS256 {
			return nil, permission.ErrInvalidToken
		}
		return []byte(cfg.OutboxSecret), nil
	}, &claims)
	if err != nil {
		return permission.ErrInvalidToken
	}
	if params.URL != claims.Payload.URL || params.Key != claims.Payload.Key || params.Status != claims.Payload.Status {
		return permission.ErrInvalidToken
	}
	return nil
}

func finalSaveFile(inst *instance.Instance, key, downloadURL string) error {
	detector, err := GetStore().GetDoc(inst, key)
	if err != nil || detector == nil || detector.ID == "" || detector.Rev == "" {
		return ErrInvalidKey
	}

	saved, err := saveFile(inst, key, *detector, downloadURL)
	if err == nil {
		// Read before the removal, which forgets the participants.
		participants := sessionParticipants(inst, key)
		_ = GetStore().RemoveDoc(inst, key)
		recordSaveActivity(inst, saved.ID, participants)
	}
	return err
}

func forceSaveFile(inst *instance.Instance, key, downloadURL string) error {
	detector, err := GetStore().GetDoc(inst, key)
	if err != nil || detector == nil || detector.ID == "" || detector.Rev == "" {
		return ErrInvalidKey
	}

	updated, err := saveFile(inst, key, *detector, downloadURL)
	if err == nil {
		if updated.ID != detector.ID {
			// The file has changed during the session and the document went
			// to a conflict copy: the next saves go to that copy too.
			_ = GetStore().UpdateSecret(inst, key, detector.ID, updated.ID)
		}
		_ = GetStore().UpdateDoc(inst, key, *updated)
		recordSaveActivity(inst, updated.ID, sessionParticipants(inst, key))
	}
	return err
}

// saveFile saves the file with content from the given URL and returns the new
// revision. A new content is captured for the editors of the session of the key.
func saveFile(inst *instance.Instance, key string, detector ConflictDetector, downloadURL string) (*ConflictDetector, error) {
	fs := inst.VFS()
	file, err := fs.FileByID(detector.ID)
	if err != nil {
		return nil, err
	}

	res, err := docserverClient.Get(downloadURL)
	if err != nil {
		return nil, err
	}
	defer func() {
		// Flush the body in case of error to allow reusing the connection with
		// Keep-Alive
		_, _ = io.Copy(io.Discard, res.Body)
		_ = res.Body.Close()
	}()
	if res.StatusCode < http.StatusOK || res.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("onlyoffice document server returned status %d", res.StatusCode)
	}

	instanceURL := inst.PageURL("/", nil)
	newfile := file.Clone().(*vfs.FileDoc)
	newfile.MD5Sum = nil // Let the VFS compute the new md5sum
	newfile.ByteSize = res.ContentLength
	if newfile.CozyMetadata == nil {
		newfile.CozyMetadata = vfs.NewCozyMetadata(instanceURL)
	}
	newfile.UpdatedAt = time.Now()
	newfile.CozyMetadata.UpdatedByApp(&metadata.UpdatedByAppEntry{
		Slug:     OOSlug,
		Date:     newfile.UpdatedAt,
		Instance: instanceURL,
	})
	newfile.CozyMetadata.UpdatedAt = newfile.UpdatedAt
	newfile.CozyMetadata.UploadedAt = &newfile.UpdatedAt
	newfile.CozyMetadata.UploadedBy = &vfs.UploadedByEntry{Slug: OOSlug}

	// If the file was renamed while OO editor was opened, the revision has
	// been changed, but we still should avoid creating a conflict if the
	// content is the same (md5sum has not changed).
	if file.Rev() != detector.Rev && !bytes.Equal(file.MD5Sum, detector.MD5Sum) {
		// Conflict: save it in a new file
		file = nil
		newfile.SetID("")
		newfile.SetRev("")
	}

	basename := newfile.DocName
	var f vfs.File
	for i := 2; i < 100; i++ {
		f, err = fs.CreateFile(newfile, file)
		if err == nil {
			break
		} else if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		ext := path.Ext(basename)
		filename := strings.TrimSuffix(path.Base(basename), ext)
		newfile.DocName = fmt.Sprintf("%s (%d)%s", filename, i, ext)
		newfile.ResetFullpath()
		_, _ = newfile.Path(inst.VFS()) // Prefill the fullpath
	}

	_, err = io.Copy(f, res.Body)
	if cerr := f.Close(); cerr != nil && err == nil {
		err = cerr
	}
	if err == nil && (file == nil || !newfile.SameContent(file)) {
		captureSave(inst, key, newfile)
	}
	updated := ConflictDetector{ID: newfile.ID(), Rev: newfile.Rev(), MD5Sum: newfile.MD5Sum}
	return &updated, err
}
