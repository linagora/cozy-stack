// Package appaccount calls the LDAP-REST API that manages the applicative
// accounts of the owner of an instance: the passwords, one per app or device,
// that third-party clients use for IMAP, SMTP, CalDAV and CardDAV.
package appaccount

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/pkg/config/config"
)

// ErrNotConfigured is returned when the context of the instance has no
// LDAP-REST API for the applicative accounts.
var ErrNotConfigured = errors.New("no applicative accounts API for this context")

// ErrNoEmail is returned when the instance has no email to find its owner in
// the directory.
var ErrNoEmail = errors.New("the instance has no email")

// ErrResponseTooLarge is returned when LDAP-REST answers more than
// maxResponseBody bytes.
var ErrResponseTooLarge = errors.New("the LDAP-REST response is too large")

// maxResponseBody bounds the answers of LDAP-REST, which list a few accounts.
const maxResponseBody = 1 << 20

// apiClient returns redirects as is: following one would turn a POST into a
// GET and answer for another resource.
var apiClient = &http.Client{
	Timeout: 10 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// Response is the answer of LDAP-REST, forwarded as is to the Settings app.
type Response struct {
	StatusCode  int
	ContentType string
	Body        []byte
}

// List returns the applicative accounts of the owner of inst.
func List(inst *instance.Instance) (*Response, error) {
	return call(inst, http.MethodGet, "", nil)
}

// Create creates an applicative account named name for the owner of inst. Its
// password is in this response only.
func Create(inst *instance.Instance, name string) (*Response, error) {
	body, err := json.Marshal(map[string]string{"name": name})
	if err != nil {
		return nil, err
	}
	return call(inst, http.MethodPost, "", body)
}

// Delete revokes the applicative account uid of the owner of inst.
func Delete(inst *instance.Instance, uid string) (*Response, error) {
	return call(inst, http.MethodDelete, "/"+url.PathEscape(uid), nil)
}

func call(inst *instance.Instance, method, suffix string, body []byte) (*Response, error) {
	cfg, ok := config.GetAppAccounts(inst.ContextName)
	if !ok {
		return nil, ErrNotConfigured
	}
	// The user is always the owner of the instance, never a value from the
	// request, so that a user only reaches their own accounts.
	if inst.Email == "" {
		return nil, ErrNoEmail
	}
	endpoint := strings.TrimSuffix(cfg.URL, "/") +
		"/api/v1/users/" + url.PathEscape(inst.Email) + "/app-accounts" + suffix
	req, err := http.NewRequest(method, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", sign(signParams{
		ServiceID: cfg.ServiceID,
		Secret:    cfg.Secret,
		Method:    method,
		Path:      req.URL.RequestURI(),
		Body:      body,
		Time:      time.Now(),
	}))

	res, err := apiClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	resBody, err := io.ReadAll(io.LimitReader(res.Body, maxResponseBody+1))
	if err != nil {
		return nil, err
	}
	if len(resBody) > maxResponseBody {
		return nil, ErrResponseTooLarge
	}
	return &Response{
		StatusCode:  res.StatusCode,
		ContentType: res.Header.Get("Content-Type"),
		Body:        resBody,
	}, nil
}

// signParams are the parts of a request covered by its HMAC signature.
type signParams struct {
	ServiceID string
	Secret    string
	Method    string
	// Path is the path and query string sent on the wire, escaped.
	Path string
	Body []byte
	Time time.Time
}

// sign returns the Authorization header that the core/auth/hmac plugin of
// LDAP-REST checks: HMAC-SHA256(secret, "METHOD|PATH|timestamp|body-hash").
func sign(p signParams) string {
	bodyHash := ""
	if len(p.Body) > 0 {
		sum := sha256.Sum256(p.Body)
		bodyHash = hex.EncodeToString(sum[:])
	}
	timestamp := p.Time.UnixMilli()
	mac := hmac.New(sha256.New, []byte(p.Secret))
	fmt.Fprintf(mac, "%s|%s|%d|%s", p.Method, p.Path, timestamp, bodyHash)
	return fmt.Sprintf("HMAC-SHA256 %s:%d:%s", p.ServiceID, timestamp, hex.EncodeToString(mac.Sum(nil)))
}
