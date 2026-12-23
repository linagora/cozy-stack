package pointer

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/stretchr/testify/require"
)

func TestDocsDelivery(t *testing.T) {
	config.UseTestFile(t)
	client := config.CouchClient()
	original := client.Transport
	t.Cleanup(func() { client.Transport = original })
	policy := config.PersonalEnsure{Enabled: true, ExclusiveDocsIngress: true, Organization: "org", InstanceID: "inst", Domain: "one.test"}
	exchange := config.RabbitExchange{Name: rabbitmq.ExchangeDrive, Kind: "topic", Queues: []config.RabbitQueue{{Name: Queue, Bindings: []string{RoutingKeyBatch}}}}
	queues := func(e config.RabbitExchange, p config.PersonalEnsure) []rabbitmq.QueueSpec {
		return new(rabbitmq.RabbitMQService).BuildExchangeSpecsForNode([]config.RabbitExchange{e}, "first", p)[0].Queues
	}
	disabled := policy
	disabled.Enabled = false
	require.Empty(t, queues(exchange, disabled))
	incomplete := policy
	incomplete.ExclusiveDocsIngress = false
	require.Empty(t, queues(exchange, incomplete))
	exchange.Queues[0].Bindings = []string{"#"}
	require.Empty(t, queues(exchange, policy))
	exchange.Queues[0].Bindings = []string{RoutingKeyBatch}
	q := queues(exchange, policy)
	require.Len(t, q, 1)
	h := q[0].Handler
	const item = `{"instance":"one.test","op":"ensure","externalId":"D","name":"Budget","role":"owner","trashed":false,"asOf":"2026-01-02T00:00:00Z"}`
	const body = `{"app":"docs-side-service","mime":"application/vnd.twake.docs","folder":"Docs","items":[` + item + `]}`
	const root = `{"_id":"io.cozy.files.root-dir","_rev":"1-r","type":"directory","path":"/"}`
	const dir = `{"_id":"folder","_rev":"1-d","type":"directory","dir_id":"io.cozy.files.root-dir","name":"Docs","path":"/Docs"}`
	const file = `{"_id":"a","_rev":"1-f","type":"file","dir_id":"folder","mime":"application/vnd.twake.docs","pointer":{"externalId":"D","role":"owner"}}`
	const manifest = `{"_id":"io.cozy.apps/docs","_rev":"1-m","slug":"docs","state":"ready","magic_folder":"Docs","intents":[{"action":"OPEN","type":["application/vnd.twake.docs"],"href":"/"}]}`
	const host = `{"_id":"inst","_rev":"2-i","domain":"one.test","context":"first","org_id":"org"}`
	const mark = `{"_id":"personal-application_vnd.twake.docs","_rev":"1-s","asOf":"2026-01-01T00:00:00Z"}`
	for _, tc := range []struct {
		name, envelope, change, value string
		want                          error
		last                          string
	}{
		{"wrong app", strings.Replace(body, "docs-side-service", "other", 1), "", "", rabbitmq.ErrMalformed, ""},
		{"wrong MIME", strings.Replace(body, docsMIME, "text/plain", 1), "", "", rabbitmq.ErrMalformed, ""},
		{"not owner", strings.Replace(body, "owner", "editor", 1), "", "", rabbitmq.ErrMalformed, ""},
		{"other instance", strings.Replace(body, "one.test", "two.test", 1), "", "", rabbitmq.ErrMalformed, ""},
		{"noncanonical document", strings.Replace(body, `"D"`, `" D "`, 1), "", "", rabbitmq.ErrMalformed, ""},
		{"invalid item cannot ack", strings.Replace(body, "Budget", "", 1), "", "", rabbitmq.ErrMalformed, ""},
		{"multiple items", strings.Replace(body, item, item+","+item, 1), "", "", rabbitmq.ErrMalformed, ""},
		{"context changed", body, "inst", strings.Replace(host, "first", "second", 1), errPersonalEnsureUnavailable, "inst"},
		{"organization instance", body, "inst", strings.Replace(host, `"org"`, `"one"`, 1), errPersonalEnsureUnavailable, "inst"},
		{"wrong org", body, "inst", strings.Replace(host, `"org"`, `"other"`, 1), errPersonalEnsureUnavailable, "inst"},
		{"not ready", body, "manifest", strings.Replace(manifest, "ready", "installing", 1), errPersonalEnsureUnavailable, "manifest"},
		{"wildcard", body, "manifest", strings.Replace(manifest, "vnd.twake.docs", "*", 1), errPersonalEnsureUnavailable, "manifest"},
		{"missing binding", body, "docs", `{}`, errPersonalEnsureUnavailable, "docs"},
		{"public parent", body, "byToken", `{"rows":[{"id":"link","doc":{"permissions":{"files":{"type":"io.cozy.files","values":["io.cozy.files.root-dir"]}}}}]}`, errPersonalEnsureUnavailable, "byToken"},
		{"unknown mark", body, "personal-application_vnd.twake.docs", `{}`, errPersonalEnsureUnavailable, "personal-application_vnd.twake.docs"},
		{"stale", body, "personal-application_vnd.twake.docs", strings.Replace(mark, "01-01", "01-03", 1), errOutsidePersonalEnsureScope, "personal-application_vnd.twake.docs"},
		{"absent", body, "a-row", strings.Replace(file, `"D"`, `"other"`, 1), errPersonalCreationUncoordinated, ""},
		{"exact intent after wildcard", body, "manifest", strings.Replace(manifest, `"intents":[`, `"intents":[{"action":"OPEN","type":["application/*"]},`, 1), errPersonalEnsureNotApplied, ""},
		{"moved private binding", body, "folder", `{"_id":"folder","_rev":"2-f","dir_id":"parent","path":"/Private/Docs","name":"Docs","type":"directory"}`, errPersonalEnsureNotApplied, ""},
		{"existing not applied", body, "", "", errPersonalEnsureNotApplied, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := map[string]string{"inst": host, "manifest": manifest, "docs": `{"_id":"docs","_rev":"1-b","directory_id":"folder"}`, "folder": dir, consts.RootDirID: root, "personal-application_vnd.twake.docs": mark,
				"_find": `{"docs":[]}`, "byToken": `{"rows":[]}`, "sharings-by-doctype": `{"rows":[]}`, "a-row": file, "a": file,
				"io-cozy-sharings": `{"doc_count":0,"update_seq":"0-a","cluster":{"n":1}}`}
			rows["parent"] = `{"_id":"parent","_rev":"1-p","type":"directory","name":"Private","path":"/Private","dir_id":"io.cozy.files.root-dir"}`
			rows[tc.change] = tc.value
			extra := ""
			count := 3
			if tc.change == "folder" {
				extra = `,{"id":"parent","doc":` + rows["parent"] + `}`
				count++
			}
			rows["io-cozy-files"] = fmt.Sprintf(`{"doc_count":%d,"update_seq":"3-a","cluster":{"n":1}}`, count)
			rows["_all_docs"] = fmt.Sprintf(`{"total_rows":%d,"rows":[{"id":"a","doc":%s},{"id":"folder","doc":%s},{"id":"io.cozy.files.root-dir","doc":%s}%s]}`, count, rows["a-row"], rows["folder"], root, extra)
			var ops []string
			client.Transport = indexTransport(func(req *http.Request) (*http.Response, error) {
				op := path.Base(req.URL.Path)
				if strings.HasSuffix(req.URL.Path, "io.cozy.apps/docs") {
					op = "manifest"
				}
				db := map[string]string{
					"inst": "global/instances/inst", "manifest": "one-test/io-cozy-apps/io.cozy.apps/docs", "docs": "one-test/io-cozy-pointers-folders/docs",
					"personal-application_vnd.twake.docs": "one-test/io-cozy-files-pointer-syncs/personal-application_vnd.twake.docs",
					"byToken":                             "one-test/io-cozy-permissions/_design/byToken/_view/byToken",
					"sharings-by-doctype":                 "one-test/io-cozy-sharings/_design/sharings-by-doctype/_view/sharings-by-doctype",
					"_find":                               "one-test/io-cozy-sharings/_find", "io-cozy-files": "one-test/io-cozy-files", "io-cozy-sharings": "one-test/io-cozy-sharings",
				}[op]
				if db == "" {
					db = "one-test/io-cozy-files/" + op
				}
				if strings.Trim(req.URL.Path, "/") != db {
					t.Errorf("path %q, want %q", req.URL.Path, db)
				}
				ops = append(ops, op)
				if req.Method != "GET" && !(req.Method == "POST" && op == "_find") {
					t.Errorf("unexpected write: %s %s", req.Method, op)
				}
				if rows[op] == "" {
					t.Errorf("unexpected path: %s", req.URL.Path)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(rows[op]))}, nil
			})
			d := amqp.Delivery{Exchange: rabbitmq.ExchangeDrive, RoutingKey: RoutingKeyBatch, Headers: amqp.Table{"user-id": "irrelevant"}, Body: []byte(tc.envelope)}
			handler := h
			if tc.name == "organization instance" {
				org := policy
				org.Organization = "one"
				handler = queues(exchange, org)[0].Handler
			}
			err := handler.Handle(context.Background(), d)
			require.ErrorIs(t, err, tc.want, "%v", ops)
			if tc.last != "" {
				require.NotEmpty(t, ops)
				require.Equal(t, tc.last, ops[len(ops)-1])
			} else if tc.want == errPersonalCreationUncoordinated || tc.want == errPersonalEnsureNotApplied {
				require.Contains(t, ops, "_all_docs")
				require.Equal(t, tc.want == errPersonalEnsureNotApplied, slices.Contains(ops, "a"))
				// A redelivery must not reuse the previous admission or inventory.
				rows["inst"] = strings.Replace(host, "one.test", "two.test", 1)
				ops = nil
				d.Redelivered = true
				require.ErrorIs(t, h.Handle(context.Background(), d), errPersonalEnsureUnavailable)
				require.Equal(t, []string{"inst"}, ops)
			} else {
				require.Empty(t, ops)
			}
		})
	}
}
