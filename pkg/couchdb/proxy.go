package couchdb

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"runtime/debug"
	"strings"

	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/logger"
	"github.com/cozy/cozy-stack/pkg/prefixer"
	"github.com/cozy/cozy-stack/pkg/realtime"
	"github.com/labstack/echo/v4"
)

// Proxy generate a httputil.ReverseProxy which forwards the request to the
// correct route.
func Proxy(db prefixer.Prefixer, doctype, path string) *httputil.ReverseProxy {
	couch := config.CouchCluster(db.DBCluster())
	transport := config.CouchClient().Transport

	director := func(req *http.Request) {
		req.URL.Scheme = couch.URL.Scheme
		req.URL.Host = couch.URL.Host
		req.Header.Del(echo.HeaderAuthorization) // drop stack auth
		req.Header.Del(echo.HeaderCookie)
		req.Header.Del("Host")
		req.URL.RawPath = "/" + makeDBName(db, doctype) + "/" + path
		req.URL.Path, _ = url.PathUnescape(req.URL.RawPath)
		if auth := couch.Auth; auth != nil {
			if p, ok := auth.Password(); ok {
				req.SetBasicAuth(auth.Username(), p)
			}
		}
	}

	return &httputil.ReverseProxy{
		Director:  director,
		Transport: transport,
	}
}

// ProxyBulkDocs generates a httputil.ReverseProxy to forward the couchdb
// request on the _bulk_docs endpoint. This endpoint is specific since it will
// mutate many document in database, the stack has to read the response from
// couch to emit the correct realtime events. A non-nil check can refuse or
// change the documents before they are sent.
func ProxyBulkDocs(db prefixer.Prefixer, doctype string, req *http.Request, check func([]JSONDoc) error) (*httputil.ReverseProxy, *http.Request, error) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, nil, err
	}

	var reqValue struct {
		Docs     []JSONDoc `json:"docs"`
		NewEdits *bool     `json:"new_edits,omitempty"`
	}

	if err = json.Unmarshal(body, &reqValue); err != nil {
		return nil, nil, echo.NewHTTPError(http.StatusBadRequest,
			"request body is not valid JSON")
	}

	var docs []JSONDoc
	// [] and not null, as CouchDB refuses {"docs": null}.
	if reqValue.Docs != nil {
		docs = make([]JSONDoc, 0, len(reqValue.Docs))
	}
	for _, doc := range reqValue.Docs {
		if strings.HasPrefix(doc.ID(), "_design/") {
			return nil, nil, echo.NewHTTPError(http.StatusBadRequest,
				"design documents cannot be written with _bulk_docs")
		}
		doc.Type = doctype
		docs = append(docs, doc)
	}

	if check != nil {
		if err = check(docs); err != nil {
			return nil, nil, err
		}
	}

	// CouchDB does not read the JSON keys as Go does (case, duplicates): it
	// gets the documents that were checked, not the body of the client.
	// JSONDoc drops _type from each document, where CouchDB used to refuse the batch.
	reqValue.Docs = docs
	if body, err = json.Marshal(reqValue); err != nil {
		return nil, nil, err
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.ContentLength = int64(len(body))

	p := Proxy(db, doctype, "_bulk_docs")
	p.Transport = &bulkTransport{
		RoundTripper: p.Transport,
		OnResponseRead: func(data []byte) {
			// The response is already sent: a panic in a hook would stop the whole stack.
			defer func() {
				if r := recover(); r != nil {
					logger.WithDomain(db.DomainName()).WithNamespace("couchdb").
						Errorf("[panic] after _bulk_docs: %v: %s", r, debug.Stack())
				}
			}()
			type respValue struct {
				ID    string `json:"id"`
				Rev   string `json:"rev"`
				OK    bool   `json:"ok"`
				Error string `json:"error"`
			}

			// When using the 'new_edits' flag (like pouchdb), the couchdb response
			// does not contain any value. We only rely on the request data and
			// expect no error.
			if reqValue.NewEdits != nil && !*reqValue.NewEdits {
				for _, doc := range docs {
					rev := doc.Rev()
					var event string
					if strings.HasPrefix(rev, "1-") {
						event = realtime.EventCreate
					} else {
						event = realtime.EventUpdate
					}
					RTEvent(db, event, &doc, nil)
				}
			} else {
				var respValues []*respValue
				if err = json.Unmarshal(data, &respValues); err != nil {
					return
				}

				for i, r := range respValues {
					if i >= len(docs) {
						break
					}
					if r.Error != "" || !r.OK {
						continue
					}
					doc := docs[i]
					var event string

					if doc.Rev() == "" {
						event = realtime.EventCreate
						doc.SetID(r.ID)
					} else if doc.Get("_deleted") == true {
						event = realtime.EventDelete
					} else {
						event = realtime.EventUpdate
					}
					doc.SetRev(r.Rev)
					RTEvent(db, event, &doc, nil)
				}
			}
		},
	}

	return p, req, nil
}

type bulkTransport struct {
	http.RoundTripper
	OnResponseRead func([]byte)
}

func (t *bulkTransport) RoundTrip(req *http.Request) (resp *http.Response, err error) {
	resp, err = t.RoundTripper.RoundTrip(req)
	if err != nil {
		return nil, newConnectionError(err)
	}
	defer func() {
		if errc := resp.Body.Close(); err == nil && errc != nil {
			err = errc
		}
	}()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusCreated {
		go t.OnResponseRead(b)
	}
	resp.Body = io.NopCloser(bytes.NewReader(b))
	return resp, nil
}
