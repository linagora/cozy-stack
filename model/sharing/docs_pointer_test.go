package sharing

import (
	"crypto/md5"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/couchdb/revision"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

func TestDocsPointerDecodeIncomingFile(t *testing.T) {
	var file FileDocWithRevisions
	require.NoError(t, json.Unmarshal([]byte(`{
		"docs_pointer": "unknown-format",
		"metadata": {"externalId": "ordinary-id"},
		"_revisions": {"start": 2, "ids": ["new", "old"]}
	}`), &file))
	require.Nil(t, file.DocsPointer)
	require.Equal(t, "ordinary-id", file.Metadata["externalId"])
	require.Equal(t, RevsStruct{Start: 2, IDs: []string{"new", "old"}}, file.Revisions)
}

func TestDocsPointerIncomingFileReplication(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	config.GetConfig().Fs.URL = &url.URL{Scheme: "file", Host: "localhost", Path: t.TempDir()}
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	require.NoError(t, couchdb.ResetDB(inst, consts.Shared))
	const id = "ad952025e2c34c5297a109678df41128"
	folderID := uuidv7()
	share := &Sharing{
		SID: uuidv7(), Rules: []Rule{{Title: "Shared files", DocType: consts.Files, Values: []string{folderID}}},
	}
	_, err := share.CreateDirForSharing(inst, &share.Rules[0], consts.RootDirID)
	require.NoError(t, err)
	remote := &vfs.DocsPointerMetadata{
		ExternalID: "remote-doc", Role: "owner", CopyOf: "remote-file",
		AsOf: time.Date(2026, 12, 16, 13, 0, 0, 0, time.UTC),
	}
	readFile := func() *vfs.FileDoc {
		doc, err := inst.VFS().FileByID(id)
		require.NoError(t, err)
		return doc
	}

	receive := func(oldRev, content, label string, needsUpload bool) {
		t.Helper()
		hash := md5.Sum([]byte(content))
		doc, err := vfs.NewFileDoc("replicated.txt", folderID, int64(len(content)), hash[:],
			"text/plain", "text", time.Now(), false, false, false, nil)
		require.NoError(t, err)
		doc.SetID(id)
		doc.Metadata = vfs.Metadata{
			"externalId": "ordinary-id", "externalRole": "ordinary-role",
			"externalAsOf": "ordinary-date", "externalCopyOf": "ordinary-origin", "label": label,
		}
		doc.DocsPointer = remote
		var chain []string
		if oldRev != "" {
			chain = append(chain, oldRev)
		}
		gen := revision.Generation(oldRev) + 1
		doc.SetRev(fmt.Sprintf("%d-%032x", gen, gen))
		chain = append(chain, doc.Rev())
		payload, err := json.Marshal(&FileDocWithRevisions{FileDoc: doc, Revisions: revsChainToStruct(chain)})
		require.NoError(t, err)
		if !needsUpload {
			var fields map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(payload, &fields))
			fields["docs_pointer"] = json.RawMessage(`"unknown-format"`)
			payload, err = json.Marshal(fields)
			require.NoError(t, err)
		}
		var incoming FileDocWithRevisions
		require.NoError(t, json.Unmarshal(payload, &incoming))
		require.Nil(t, incoming.DocsPointer)
		key, err := share.SyncFile(inst, &incoming)
		require.NoError(t, err)
		if needsUpload {
			require.NotNil(t, key)
			require.NoError(t, share.HandleFileUpload(inst, key.Key, func(fs vfs.VFS, newdoc, olddoc *vfs.FileDoc) error {
				f, err := fs.CreateFile(newdoc, olddoc)
				if err != nil {
					return err
				}
				_, err = f.Write([]byte(content))
				if err != nil {
					_ = f.Close()
					return err
				}
				return f.Close()
			}))
		} else {
			require.Nil(t, key)
		}
		current := readFile()
		require.Equal(t, doc.Metadata, current.Metadata)
		f, err := inst.VFS().OpenFile(current)
		require.NoError(t, err)
		body, err := io.ReadAll(f)
		require.NoError(t, f.Close())
		require.NoError(t, err)
		require.Equal(t, content, string(body))
	}

	receive("", "one", "new", true)
	current := readFile()
	require.Nil(t, current.DocsPointer)

	local := &vfs.DocsPointerMetadata{
		ExternalID: "local-doc", Role: "reader", CopyOf: "local-file",
		AsOf: time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC),
	}
	current.DocsPointer = local
	require.NoError(t, couchdb.UpdateDoc(inst, current))
	receive(current.Rev(), "one", "metadata-only", false)
	current = readFile()
	require.Equal(t, local, current.DocsPointer)

	receive(current.Rev(), "two", "new-content", true)
	require.Equal(t, local, readFile().DocsPointer)

	outgoing := couchdb.JSONDoc{Type: consts.Files}
	require.NoError(t, couchdb.GetDoc(inst, consts.Files, id, &outgoing))
	require.Contains(t, outgoing.M, "docs_pointer")
	share.TransformFileToSent(outgoing.M, []byte{1, 2}, 0)
	require.NotContains(t, outgoing.M, "docs_pointer")
	require.Equal(t, "ordinary-id", outgoing.M["metadata"].(map[string]any)["externalId"])
}
