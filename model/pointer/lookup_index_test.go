package pointer

import (
	"testing"

	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/prefixer"
	"github.com/stretchr/testify/require"
)

// refuseIndex makes CouchDB answer no_usable_index to the next requests, as
// CouchDB 3.2 may do on an index it has just defined.
func refuseIndex(t *testing.T, refusals *int) {
	t.Helper()
	findDocs = func(db prefixer.Prefixer, doctype string, req *couchdb.FindRequest, out interface{}) error {
		if *refusals > 0 {
			*refusals--
			return &couchdb.Error{StatusCode: 400, Name: "no_usable_index", Reason: "No index exists for this sort"}
		}
		return couchdb.FindDocs(db, doctype, req, out)
	}
	t.Cleanup(func() { findDocs = couchdb.FindDocs })
}

func TestLookupWaitsForANewIndex(t *testing.T) {
	inst := pointerInstance(t)
	require.NoError(t, deliver(batchOf(ensureOf(inst, "doc", "Plan.docs-note", "owner"))))
	refusals := 3
	refuseIndex(t, &refusals)
	r, err := NewScopeResolver(inst)
	require.NoError(t, err)
	files, err := r.FindTrustedByExternalID(docsMime, "doc", ScopePersonal)
	require.NoError(t, err)
	require.Len(t, files, 1)
	require.Zero(t, refusals)
}
