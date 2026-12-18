package vfs

import (
	"errors"
	"net/http"
	"testing"

	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/stretchr/testify/require"
)

func TestShouldRollbackCreateDir(t *testing.T) {
	for _, tc := range []struct {
		name      string
		code      int
		errorName string
		reason    string
		want      bool
	}{
		{"unconfirmed bad request", http.StatusBadRequest, "bad_request", "", false},
		{"unconfirmed bad ID", http.StatusBadRequest, "bad_id", "", false},
		{"unconfirmed missing database", http.StatusNotFound, "not_found", "no_db_file", false},
		{"not found", http.StatusNotFound, "not_found", "missing", false},
		{"unconfirmed ID conflict", http.StatusConflict, "conflict", "", false},
		{"unconfirmed 413", http.StatusRequestEntityTooLarge, "document_too_large", "", false},
		{"unreadable error", http.StatusRequestEntityTooLarge, "wrong_json", "", false},
		{"interrupted write", http.StatusServiceUnavailable, "no_couch", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := &couchdb.Error{StatusCode: tc.code, Name: tc.errorName, Reason: tc.reason}
			require.Equal(t, tc.want, ShouldRollbackCreateDir(&couchdbIndexer{}, &DirDoc{}, err))
		})
	}
	err := errors.New("no confirmation")
	namedWithRev := &DirDoc{DocID: "directory", DocRev: "1-abc"}
	require.True(t, ShouldRollbackCreateDir(&couchdbIndexer{}, namedWithRev, err))
	require.True(t, ShouldRollbackCreateDir(nil, &DirDoc{}, err), "other indexers retain the previous rollback")
}
