package sharing

import (
	"bytes"
	"net/url"
	"path"
	"strings"

	"github.com/cozy/cozy-stack/model/capture"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/office"
	"github.com/cozy/cozy-stack/model/settings"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/jsonapi"
	jwt "github.com/golang-jwt/jwt/v5"
)

type apiOfficeURL struct {
	FileID     string      `json:"_id,omitempty"`
	DocID      string      `json:"document_id"`
	Subdomain  string      `json:"subdomain"`
	Protocol   string      `json:"protocol"`
	Instance   string      `json:"instance"`
	Sharecode  string      `json:"sharecode,omitempty"`
	PublicName string      `json:"public_name,omitempty"`
	OO         *onlyOffice `json:"onlyoffice,omitempty"`
}

type onlyOffice struct {
	URL          string           `json:"url,omitempty"`
	Token        string           `json:"token,omitempty"`
	Type         string           `json:"documentType"`
	Doc          onlyOfficeDoc    `json:"document"`
	EditorConfig onlyOfficeEditor `json:"editorConfig"`
	Editor       onlyOfficeEditor `json:"editor"`
}

type onlyOfficeDoc struct {
	FileType    string `json:"fileType,omitempty"`
	Key         string `json:"key"`
	Title       string `json:"title,omitempty"`
	URL         string `json:"url"`
	Permissions struct {
		Edit bool `json:"edit"`
	} `json:"permissions"`
	Info struct {
		Owner    string `json:"owner,omitempty"`
		Uploaded string `json:"uploaded,omitempty"`
	} `json:"info"`
}

type onlyOfficeEditor struct {
	Callback string `json:"callbackUrl"`
	Lang     string `json:"lang,omitempty"`
	Mode     string `json:"mode"`
	Custom   struct {
		CompactHeader bool `json:"compactHeader"`
		Customer      struct {
			Address string `json:"address"`
			Logo    string `json:"logo"`
			Mail    string `json:"mail"`
			Name    string `json:"name"`
			WWW     string `json:"www"`
		} `json:"customer"`
		Feedback  bool `json:"feedback"`
		ForceSave bool `json:"forcesave"`
		GoBack    bool `json:"goback"`
	} `json:"customization"`
}

func (e *onlyOfficeEditor) sanitizeClaims() {
	e.Lang = ""
	e.Custom.Customer.Address = ""
	e.Custom.Customer.Logo = ""
	e.Custom.Customer.Mail = ""
	e.Custom.Customer.Name = ""
	e.Custom.Customer.WWW = ""
}

func (o *apiOfficeURL) ID() string                             { return o.FileID }
func (o *apiOfficeURL) Rev() string                            { return "" }
func (o *apiOfficeURL) DocType() string                        { return consts.OfficeURL }
func (o *apiOfficeURL) Clone() couchdb.Doc                     { cloned := *o; return &cloned }
func (o *apiOfficeURL) SetID(id string)                        { o.FileID = id }
func (o *apiOfficeURL) SetRev(rev string)                      {}
func (o *apiOfficeURL) Relationships() jsonapi.RelationshipMap { return nil }
func (o *apiOfficeURL) Included() []jsonapi.Object             { return nil }
func (o *apiOfficeURL) Links() *jsonapi.LinksList              { return nil }
func (o *apiOfficeURL) Fetch(field string) []string            { return nil }

func (o *apiOfficeURL) sign(cfg *config.Office) (string, error) {
	if cfg == nil || cfg.InboxSecret == "" {
		return "", nil
	}

	claims := *o.OO
	claims.URL = ""
	claims.Doc.Title = ""
	claims.Doc.Info.Owner = ""
	claims.Doc.Info.Uploaded = ""
	claims.EditorConfig.sanitizeClaims()
	claims.Editor.sanitizeClaims()
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, &claims)
	return token.SignedString([]byte(cfg.InboxSecret))
}

func (o *onlyOffice) GetExpirationTime() (*jwt.NumericDate, error) { return nil, nil }
func (o *onlyOffice) GetIssuedAt() (*jwt.NumericDate, error)       { return nil, nil }
func (o *onlyOffice) GetNotBefore() (*jwt.NumericDate, error)      { return nil, nil }
func (o *onlyOffice) GetIssuer() (string, error)                   { return "", nil }
func (o *onlyOffice) GetSubject() (string, error)                  { return "", nil }
func (o *onlyOffice) GetAudience() (jwt.ClaimStrings, error)       { return nil, nil }

// OfficeOpener can be used to find the parameters for opening an office document.
type OfficeOpener struct {
	*FileOpener
	// User is the person opening the document as their instance, or nil when
	// the opener is not a person (anonymous share, service token).
	User *instance.Instance
	// Origin says who opens the document, and through what, or nil when the
	// request has no actor.
	Origin *capture.Origin
}

// Open will return an OfficeOpener for the given file. user is the person
// opening the document, or nil when the opener is not a person: it records the
// personal recent of the opening.
func OpenOffice(inst *instance.Instance, fileID string, user *instance.Instance) (*OfficeOpener, error) {
	file, err := inst.VFS().FileByID(fileID)
	if err != nil {
		return nil, err
	}

	// Check that the file is an office document
	if !office.IsOfficeDocument(file) {
		return nil, office.ErrInvalidFile
	}

	opener, err := NewFileOpener(inst, file)
	if err != nil {
		return nil, err
	}
	return &OfficeOpener{FileOpener: opener, User: user}, nil
}

// GetResult looks if the file can be opened locally or not, which code can be
// used in case of a shared office document, and other parameters.. and returns
// the information.
func (o *OfficeOpener) GetResult(memberIndex int, readOnly bool) (jsonapi.Object, error) {
	// Before the request, which can switch to a nested sharing
	publicName := o.publicName()
	prepared, err := o.PrepareOpenFileRequest(memberIndex, readOnly)
	if err != nil {
		return nil, err
	}
	var result *apiOfficeURL
	if prepared.Opts == nil {
		result, err = o.openLocalDocument(prepared.MemberIndex, prepared.ReadOnly)
	} else {
		result, err = o.openSharedDocument(prepared)
	}
	if err != nil {
		return nil, err
	}

	result.FileID = o.File.ID()
	if publicName != "" {
		result.PublicName = publicName
	}
	return result, nil
}

func (o *OfficeOpener) openLocalDocument(memberIndex int, readOnly bool) (*apiOfficeURL, error) {
	cfg := office.GetConfig(o.Inst.ContextName)
	if cfg == nil || cfg.OnlyOfficeURL == "" {
		return nil, office.ErrNoServer
	}

	// Create a local result
	params, err := o.OpenLocalFileForMember(memberIndex, readOnly)
	if err != nil {
		return nil, err
	}
	doc := apiOfficeURL{
		DocID:     params.FileID,
		Protocol:  params.Protocol,
		Subdomain: params.Subdomain,
		Instance:  params.Instance,
		Sharecode: params.Sharecode,
	}

	// Fill the parameters for the Document Server
	mode := "edit"
	if readOnly || o.File.Trashed {
		mode = "view"
	}
	download, err := o.downloadURL()
	if err != nil {
		o.Inst.Logger().WithNamespace("office").
			Infof("Cannot build download URL: %s", err)
		return nil, ErrInternalServerError
	}
	key, err := office.GetStore().GetSecretByID(o.Inst, o.File.ID())
	if err != nil {
		o.Inst.Logger().WithNamespace("office").
			Infof("Cannot get secret from store: %s", err)
		return nil, ErrInternalServerError
	}
	if key != "" {
		doc, err := office.GetStore().GetDoc(o.Inst, key)
		if err != nil {
			o.Inst.Logger().WithNamespace("office").
				Infof("Cannot get doc from store: %s", err)
			return nil, ErrInternalServerError
		}
		if shouldOpenANewVersion(o.File, doc) {
			key = ""
		}
	}
	if key == "" {
		detector := office.ConflictDetector{ID: o.File.ID(), Rev: o.File.Rev(), MD5Sum: o.File.MD5Sum}
		key, err = office.GetStore().AddDoc(o.Inst, detector)
	}
	if err != nil {
		o.Inst.Logger().WithNamespace("office").
			Infof("Cannot add doc to store: %s", err)
		return nil, ErrInternalServerError
	}
	office.OpenSession(o.Inst, o.User, o.File, o.inDrive(), key)
	if mode == "edit" {
		office.RememberEditor(o.Inst, o.Origin, key)
	}
	publicName, _ := settings.PublicName(o.Inst)
	doc.OO = &onlyOffice{
		URL:  cfg.OnlyOfficeURL,
		Type: documentType(o.File),
	}
	doc.OO.Doc.FileType = fileType(o.File)
	doc.OO.Doc.Permissions.Edit = mode == "edit"
	doc.OO.Doc.Key = key
	doc.OO.Doc.Title = o.File.DocName
	doc.OO.Doc.URL = download
	doc.OO.Doc.Info.Owner = publicName
	doc.OO.Doc.Info.Uploaded = uploadedDate(o.File)
	editor := onlyOfficeEditor{}
	editor.Callback = o.Inst.PageURL("/office/callback", nil)
	editor.Lang = o.Inst.Locale
	editor.Mode = mode
	editor.Custom.CompactHeader = true
	editor.Custom.Customer.Address = "\"Le Surena\" Face au 5 Quai Marcel Dassault 92150 Suresnes"
	editor.Custom.Customer.Logo = o.Inst.FromURL(&url.URL{Path: "/assets/icon-192.png"})
	editor.Custom.Customer.Mail = o.Inst.SupportEmailAddress()
	editor.Custom.Customer.Name = "Twake Workplace"
	editor.Custom.Customer.WWW = "twake.app"
	editor.Custom.Feedback = false
	editor.Custom.ForceSave = true
	editor.Custom.GoBack = false
	doc.OO.EditorConfig = editor
	doc.OO.Editor = editor

	token, err := doc.sign(cfg)
	if err != nil {
		return nil, err
	}
	doc.OO.Token = token
	return &doc, nil
}

func (o *OfficeOpener) openSharedDocument(prepared *PreparedRequest) (*apiOfficeURL, error) {
	res, err := o.RequestSharedFile(prepared, "/office/"+prepared.XoredID+"/open")
	if res != nil {
		defer res.Body.Close()
	}
	if res != nil && res.StatusCode == 404 {
		return o.openLocalDocument(prepared.MemberIndex, prepared.ReadOnly)
	}
	if err != nil {
		o.Inst.Logger().WithNamespace("office").Infof("openSharedDocument error: %s", err)
		return nil, ErrInternalServerError
	}
	var doc apiOfficeURL
	if _, err := jsonapi.BindResponse(res.Body, &doc); err != nil {
		return nil, err
	}
	doc.OO = nil
	return &doc, nil
}

// inDrive tells, on the owner of the document, whether a drive gives the
// document to the opening user: it is called on the instance of the owner, as
// the shared drive proxy forwards the opening to the /office route of the
// owner. It is false when the user owns the document, or opens it outside of a
// drive (a classic sharing). The drive comes from the position of the document,
// never from the route or the code of the request.
func (o *OfficeOpener) inDrive() bool {
	if o.User == nil || o.User.Domain == o.Inst.Domain {
		return false
	}
	// Without a drive, error included, the opening records nothing.
	inDrive, _ := InDrive(o.User, o.Inst, nil, o.File)
	return inDrive
}

// downloadURL returns an URL where the Document Server can download the file.
func (o *OfficeOpener) downloadURL() (string, error) {
	secret, err := vfs.GetStore().AddFile(o.Inst, vfs.FileIDPrefix+o.File.ID())
	if err != nil {
		return "", err
	}
	query := url.Values{office.DocumentServerParam: {"1"}}
	return o.Inst.PageURL("/files/downloads/"+secret+"/"+o.File.DocName, query), nil
}

// uploadedDate returns the uploaded date for a file in the date format used by
// OnlyOffice
func uploadedDate(f *vfs.FileDoc) string {
	date := f.CreatedAt
	if f.CozyMetadata != nil && f.CozyMetadata.UploadedAt != nil {
		date = *f.CozyMetadata.UploadedAt
	}
	return date.Format("2006-01-02 3:04 PM")
}

// documentType returns the document type parameter for Only Office
// Cf https://api.onlyoffice.com/editors/config/#documentType
func documentType(f *vfs.FileDoc) string {
	switch f.Class {
	case "pdf":
		return "pdf"
	case "spreadsheet":
		return "cell"
	case "slide":
		return "slide"
	default:
		return "word"
	}
}

// fileType returns the extension expected by the OnlyOffice document config.
func fileType(f *vfs.FileDoc) string {
	return strings.ToLower(strings.TrimPrefix(path.Ext(f.DocName), "."))
}

func shouldOpenANewVersion(file *vfs.FileDoc, detector *office.ConflictDetector) bool {
	if detector == nil {
		return true
	}
	cm := file.CozyMetadata
	if cm != nil && cm.UploadedBy != nil && cm.UploadedBy.Slug == office.OOSlug {
		return false
	}
	if bytes.Equal(file.MD5Sum, detector.MD5Sum) {
		return false
	}
	return true
}
