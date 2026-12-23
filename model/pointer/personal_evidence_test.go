package pointer

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"testing"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/stretchr/testify/require"
)

func TestInspectPersonalDocument(t *testing.T) {
	config.UseTestFile(t)
	client := config.CouchClient()
	original := client.Transport
	t.Cleanup(func() { client.Transport = original })
	inst := &instance.Instance{Domain: "pointer.example.test"}
	const hit = `"pointer":{"externalId":"doc"}`
	const other = `"pointer":{"externalId":"other"}`
	for _, tc := range []struct {
		name, first, last, fault string
		want                     personalDocumentState
	}{
		{"complete without match", other, other, "", personalDocumentAbsent},
		{"first after boundary", other, hit, "", personalDocumentExisting},
		{"second match", hit, hit, "", personalDocumentAmbiguous},
		{"changed MIME", other, hit, "rename", personalDocumentAmbiguous},
		{"trash", other, hit + `,"trashed":true`, "", personalDocumentAmbiguous},
		{"pending copy", other, `"pointer":{"copyOf":"source","externalId":"other"}`, "", personalDocumentAmbiguous},
		{"legacy", other, `"metadata":{"externalId":"doc"}`, "", personalDocumentAmbiguous},
		{"legacy copy", other, `"metadata":{"externalCopyOf":null}`, "", personalDocumentAmbiguous},
		{"owned drive", other, hit, "drive", personalDocumentAbsent},
		{"parent unavailable", other, hit, "parent", personalDocumentAmbiguous},
		{"late read failure", other, hit, "failure", personalDocumentAmbiguous},
		{"late failure after match", hit, other, "failure", personalDocumentAmbiguous},
		{"missing boundary", other, hit, "lost", personalDocumentAmbiguous},
		{"short scan", other, hit, "short", personalDocumentAmbiguous},
		{"missing drive list", other, hit, "null", personalDocumentAmbiguous},
		{"malformed topology", other, hit, "malformed", personalDocumentAmbiguous},
		{"replication changed", other, hit, "changed", personalDocumentAmbiguous},
		{"replicated files", other, other, "replicas", personalDocumentAmbiguous},
		{"unknown sharing topology", other, hit, "unknown", personalDocumentAmbiguous},
		{"files changed", other, other, "io-cozy-files", personalDocumentAmbiguous},
		{"drives changed", other, hit, "io-cozy-sharings", personalDocumentAmbiguous},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const root = `{"_id":"io.cozy.files.root-dir","_rev":"1-r","type":"directory","path":"/"}`
			file := func(id, mime, fields string) couchdb.AllDocsRow {
				doc := fmt.Sprintf(`{"_id":%q,"_rev":"1-f","type":"file","dir_id":%q,"mime":%q,%s}`, id, consts.RootDirID, mime, fields)
				return couchdb.AllDocsRow{ID: id, Doc: json.RawMessage(doc)}
			}
			rows := []couchdb.AllDocsRow{{ID: "_design/index"}, file("a", "text/plain", tc.first)}
			for i := 0; i < 97; i++ {
				rows = append(rows, file(fmt.Sprintf("b%02d", i), "text/plain", other))
			}
			mime := "text/plain"
			if tc.fault == "rename" {
				mime = "text/csv"
			}
			rows = append(rows, couchdb.AllDocsRow{ID: consts.RootDirID, Doc: json.RawMessage(root)}, file("z", mime, tc.last))
			reads := map[string]int{}
			client.Transport = indexTransport(func(req *http.Request) (*http.Response, error) {
				if req.Body != nil {
					defer req.Body.Close()
				}
				op := path.Base(req.URL.Path)
				status, body := 200, ""
				if op != "_find" {
					require.Equal(t, http.MethodGet, req.Method)
				}
				reads[op]++
				switch op {
				case "io-cozy-files", "io-cozy-sharings":
					seq := "1-abc"
					if tc.fault == op && reads[op] > 1 {
						seq = "2-def"
					}
					n := 1
					if (tc.fault == "replicas" || (tc.fault == "changed" && reads[op] > 1)) && op == "io-cozy-files" {
						n = 3
					}
					body = fmt.Sprintf(`{"update_seq":%q,"doc_count":%d,"cluster":{"n":%d}}`, seq, len(rows), n)
					if tc.fault == "malformed" {
						body = `{"update_seq":"1-abc","cluster":{"n":"1"}}`
					}
					if tc.fault == "unknown" && op == "io-cozy-sharings" {
						body = `{"update_seq":"1-abc"}`
					}
				case "_find":
					body = `{"docs":[]}`
					if tc.fault == "null" {
						body = `{"docs":null}`
					}
					if tc.fault == "drive" {
						body = `{"docs":[{"_id":"drive","rules":[{"doctype":"io.cozy.files","values":["io.cozy.files.root-dir"]}]}]}`
					}
				case consts.RootDirID:
					body = root
					if tc.fault == "parent" {
						status, body = 404, `{"error":"not_found","reason":"missing"}`
					}
				case "_all_docs":
					q := req.URL.Query()
					require.Equal(t, "true", q.Get("include_docs"))
					require.Equal(t, "100", q.Get("limit"))
					require.Empty(t, q.Get("skip"))
					page := rows[:100]
					if reads[op] > 1 {
						require.Equal(t, 2, reads[op])
						require.Equal(t, `"io.cozy.files.root-dir"`, q.Get("startkey"))
						page = rows[99:]
						if tc.fault == "lost" {
							page = page[1:]
						}
						if tc.fault == "short" {
							page = page[:1]
						}
					}
					data, err := json.Marshal(couchdb.AllDocsResponse{TotalRows: len(rows), Rows: page})
					require.NoError(t, err)
					body = string(data)
					if reads[op] == 2 && tc.fault == "failure" {
						status, body = 400, `{"error":"bad_request","reason":"late failure"}`
					}
				default:
					t.Fatalf("unexpected request: %s", req.URL.Path)
				}
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			if tc.fault == "replicas" || tc.fault == "malformed" {
				status, err := couchdb.DBStatus(inst, consts.Files)
				require.NoError(t, err)
				data, err := json.Marshal(status)
				require.NoError(t, err)
				require.Contains(t, string(data), `"update_seq":"1-abc"`)
				require.NotContains(t, string(data), "cluster")
				require.NotContains(t, string(data), "SingleReplica")
			}
			state, id, err := inspectPersonalDocument(inst, "text/plain", "doc")
			switch tc.fault {
			case "", "drive", "rename":
				require.NoError(t, err)
			case "failure":
				require.ErrorContains(t, err, "late failure")
			default:
				require.Error(t, err)
			}
			require.Equal(t, tc.want, state)
			if state == personalDocumentExisting {
				require.Equal(t, "z", id)
			} else {
				require.Empty(t, id)
			}
		})
	}
}
