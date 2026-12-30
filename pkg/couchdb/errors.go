package couchdb

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// This file contains error handling code for couchdb request
// Possible errors in connecting to couchdb
// 503 Service Unavailable when the stack cant connect to couchdb or when
// 		 couchdb response is interrupted mid-stream
// 500 When the viper provided configuration does not allow us to properly
// 		 call http.newRequest, ie. wrong couchdbURL config,
//       or when CouchDB has a bug

// Possible native couchdb errors
// 400 Bad Request : Bad request structure. The error can indicate an error
// 		with the request URL, path or headers. Differences in the supplied MD5
// 		hash and content also trigger this error, as this may indicate message
// 		corruption.
// 401 Unauthorized : The item requested was not available using the supplied
// 		authorization, or authorization was not supplied.
// 		{"error":"unauthorized","reason":"You are not a server admin."}
// 		{"error":"unauthorized","reason":"Name or password is incorrect."}
// 403 Forbidden : The requested item or operation is forbidden.
// 404 Not Found : The requested content could not be found. The content will
// 		include further information, as a JSON object, if available.
// 		**The structure will contain two keys, error and reason.**
//    {"error":"not_found","reason":"deleted"}
//    {"error":"not_found","reason":"missing"}
//    {"error":"not_found","reason":"no_db_file"}
// 405 Resource Not Allowed : A request was made using an invalid HTTP request
// 		type for the URL requested. For example, you have requested a PUT when a
// 		POST is required. Errors of this type can also triggered by invalid URL
// 		strings.
// 406 Not Acceptable : The requested content type is not supported by the
// 		server.
// 409 Conflict : Request resulted in an update conflict.
// 		{"error":"conflict","reason":"Document update conflict."}
// 412 Precondition Failed : The request headers from the client and the
// 		capabilities of the server do not match.
// 415 Bad Content Type : The content types supported, and the content type of
// 		the information being requested or submitted indicate that the content
// 		type is not supported.
// 416 Requested Range Not Satisfiable : The range specified in the request
// 		header cannot be satisfied by the server.
// 417 Expectation Failed : When sending documents in bulk, the bulk load
// 		operation failed.
// 500 Internal Server Error : The request was invalid, either because the
// 		supplied JSON was invalid, or invalid information was supplied as part
// 		of the request.

// Error represent an error from couchdb
type Error struct {
	StatusCode  int    `json:"status_code"`
	CouchdbJSON []byte `json:"-"`
	Name        string `json:"error"`
	Reason      string `json:"reason"`
	Original    error  `json:"-"`

	requestNotSent             bool
	directResponse             bool
	directoryCreateSetupFailed bool
}

func (e *Error) Error() string {
	msg := fmt.Sprintf("CouchDB(%s): %s", e.Name, e.Reason)
	if e.Original != nil {
		msg += " - " + e.Original.Error()
	}
	return msg
}

// JSON returns the json representation of this error
func (e *Error) JSON() map[string]interface{} {
	jsonMap := map[string]interface{}{
		"ok":     false,
		"status": strconv.Itoa(e.StatusCode),
		"error":  e.Name,
		"reason": e.Reason,
	}
	if e.Original != nil {
		jsonMap["original"] = e.Original.Error()
	}
	return jsonMap
}

// IsCouchError returns whether or not one error from the error
// tree is of type couchdb.Error.
func IsCouchError(err error) (*Error, bool) {
	var couchErr *Error

	isCouchErr := errors.As(err, &couchErr)

	return couchErr, isCouchErr
}

// IsInternalServerError checks if an error from the error tree
// contains a CouchDB error with a 5xx code
func IsInternalServerError(err error) bool {
	var couchErr *Error

	if ok := errors.As(err, &couchErr); !ok {
		return false
	}

	return couchErr.StatusCode/100 == 5
}

// IsNoDatabaseError checks if an error from the error tree
// contains a CouchDB a "no_db_file" error.
func IsNoDatabaseError(err error) bool {
	var couchErr *Error

	if ok := errors.As(err, &couchErr); !ok {
		return false
	}

	return couchErr.Reason == "no_db_file" ||
		couchErr.Reason == "Database does not exist."
}

// IsNotFoundError checks if an error from the error tree
// contains a CouchDB a "not_found" error.
func IsNotFoundError(err error) bool {
	var couchErr *Error

	if ok := errors.As(err, &couchErr); !ok {
		return false
	}

	return (couchErr.Name == "not_found" ||
		couchErr.Reason == "no_db_file" ||
		couchErr.Reason == "Database does not exist.")
}

// IsDeletedError  checks if an error from the error tree
// contains a CouchDB a "not_found" error with the "deleted"
// reason. It means that a document has existed but is
// now deleted.
func IsDeletedError(err error) bool {
	var couchErr *Error

	if ok := errors.As(err, &couchErr); !ok {
		return false
	}

	return couchErr.Name == "not_found" && couchErr.Reason == "deleted"
}

// IsFileExists checks if an error from the error tree
// contains a CouchDB a "file_exists" error.
func IsFileExists(err error) bool {
	var couchErr *Error

	if ok := errors.As(err, &couchErr); !ok {
		return false
	}

	return couchErr.Name == "file_exists"
}

// IsConflictError checks if an error from the error tree
// contains a CouchDB 409 (Conflict) status code.
func IsConflictError(err error) bool {
	var couchErr *Error

	if ok := errors.As(err, &couchErr); !ok {
		return false
	}

	return couchErr.StatusCode == http.StatusConflict
}

// IsNoUsableIndexError checks if an error from the error tree
// contains a "no_usable_index" error.
func IsNoUsableIndexError(err error) bool {
	var couchErr *Error

	if ok := errors.As(err, &couchErr); !ok {
		return false
	}

	return couchErr.Name == "no_usable_index"
}

func isIndexError(err error) bool {
	var couchErr *Error

	if ok := errors.As(err, &couchErr); !ok {
		return false
	}

	return strings.Contains(couchErr.Reason, "mango_idx")
}

func isBadArgError(err error) bool {
	var couchErr *Error

	if ok := errors.As(err, &couchErr); !ok {
		return false
	}

	return strings.Contains(couchErr.Reason, "badarg")
}

// IsRequestNotSent reports failures known to precede a CouchDB write.
// Encoding failures are distinct from response decoding and transport errors.
func IsRequestNotSent(err error) bool {
	var marshaler *json.MarshalerError
	var unsupportedType *json.UnsupportedTypeError
	var unsupportedValue *json.UnsupportedValueError
	if errors.As(err, &marshaler) || errors.As(err, &unsupportedType) || errors.As(err, &unsupportedValue) {
		return true
	}
	couchErr, ok := IsCouchError(err)
	return ok && couchErr.requestNotSent
}

// IsDirectoryCreateConflict reports a confirmed CouchDB conflict on a directory create.
func IsDirectoryCreateConflict(err error) bool {
	couchErr, ok := IsCouchError(err)
	return ok && couchErr.directResponse && couchErr.StatusCode == http.StatusConflict && couchErr.Name == "conflict"
}

// directoryCreateSetupError means the initial write found no database and
// database setup failed before another directory write could be attempted.
type directoryCreateSetupError struct{ error }

func (e directoryCreateSetupError) Unwrap() error { return e.error }

func markDirectoryCreateSetupFailed(err error) error {
	// Keep the concrete type used by the HTTP error handler.
	if couchErr, ok := err.(*Error); ok {
		rejection := *couchErr
		rejection.directoryCreateSetupFailed = true
		return &rejection
	}
	return directoryCreateSetupError{err}
}

// IsDirectoryCreateRejected reports a recognized rejection of the directory write.
func IsDirectoryCreateRejected(err error) bool {
	var setupErr directoryCreateSetupError
	if errors.As(err, &setupErr) {
		return true
	}
	couchErr, ok := IsCouchError(err)
	if !ok {
		return false
	}
	if couchErr.directoryCreateSetupFailed {
		return true
	}
	return IsCreateRejectionResponse(err)
}

// IsCreateRejectionResponse reports a recognized CouchDB rejection response
// without a redirect followed by the client. This does not detect a replay by
// an intermediary; the caller must establish that separately before rollback.
func IsCreateRejectionResponse(err error) bool {
	couchErr, ok := IsCouchError(err)
	if !ok || !couchErr.directResponse {
		return false
	}
	switch couchErr.StatusCode {
	case http.StatusBadRequest:
		return couchErr.Name == "bad_request"
	case http.StatusUnauthorized:
		return couchErr.Name == "unauthorized"
	case http.StatusForbidden:
		return couchErr.Name == "forbidden"
	case http.StatusNotFound:
		return IsNoDatabaseError(err)
	case http.StatusConflict:
		return couchErr.Name == "conflict"
	case http.StatusRequestEntityTooLarge:
		return couchErr.Name == "document_too_large"
	default:
		return false
	}
}

func newRequestError(originalError error) error {
	return &Error{
		StatusCode:     http.StatusServiceUnavailable,
		Name:           "no_couch",
		Reason:         "could not create a request to the server",
		Original:       cleanURLError(originalError),
		requestNotSent: true,
	}
}

func newConnectionError(originalError error) *Error {
	return &Error{
		StatusCode: http.StatusServiceUnavailable,
		Name:       "no_couch",
		Reason:     "could not create connection with the server",
		Original:   cleanURLError(originalError),
	}
}

func newIOReadError(originalError error) error {
	return &Error{
		StatusCode: http.StatusServiceUnavailable,
		Name:       "no_couch",
		Reason:     "could not read data from the server",
		Original:   cleanURLError(originalError),
	}
}

func newDefinedIDError() error {
	return &Error{
		StatusCode: http.StatusBadRequest,
		Name:       "defined_id",
		Reason:     "document _id should be empty",
	}
}

func newBadIDError(id string) error {
	return &Error{
		StatusCode:     http.StatusBadRequest,
		Name:           "bad_id",
		Reason:         fmt.Sprintf("Unsuported couchdb operation %s", id),
		requestNotSent: true,
	}
}

func unoptimalError() error {
	return &Error{
		StatusCode: http.StatusBadRequest,
		Name:       "no_index",
		Reason:     "no matching index found, create an index",
	}
}

func newCouchdbError(statusCode int, couchdbJSON []byte) error {
	err := &Error{
		CouchdbJSON: couchdbJSON,
	}
	parseErr := json.Unmarshal(couchdbJSON, err)
	if parseErr != nil {
		err.Name = "wrong_json"
		err.Reason = parseErr.Error()
	}
	err.StatusCode = statusCode
	return err
}

func cleanURLError(e error) error {
	if erru, ok := e.(*url.Error); ok {
		u, err := url.Parse(erru.URL)
		if err != nil {
			return erru
		}
		if u.User == nil {
			return erru
		}
		u.User = nil
		return &url.Error{
			Op:  erru.Op,
			URL: u.String(),
			Err: erru.Err,
		}
	}
	return e
}
