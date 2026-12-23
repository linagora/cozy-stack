package pointer

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/stretchr/testify/require"
)

func TestPersonalEnsureSelection(t *testing.T) {
	config.UseTestFile(t)
	client := config.CouchClient()
	original := client.Transport
	t.Cleanup(func() { client.Transport = original })
	inst := &instance.Instance{Domain: "one.test"}
	target := personalEnsureTarget{instance: inst.Domain, document: "D", app: "docs-side-service", mime: "application/vnd.twake.docs"}
	const item = `{"instance":"one.test","op":"ensure","externalId":"D","name":"Budget","role":"owner","trashed":false,"asOf":"2026-01-02T00:00:00Z"}`
	const envelope = `{"app":"docs-side-service","mime":"application/vnd.twake.docs","folder":"Docs","items":[%s]}`
	const root = `{"_id":"io.cozy.files.root-dir","_rev":"1-r","type":"directory","path":"/"}`
	const file = `{"_id":"a","_rev":"1-a","type":"file","dir_id":"io.cozy.files.root-dir","mime":"application/vnd.twake.docs","pointer":{"externalId":"D"}}`
	for _, tc := range []struct {
		name, items, row, reread string
		want                     personalDocumentState
	}{
		{"existing", item, file, file, personalDocumentExisting},
		{"absent", item, strings.Replace(file, `"D"`, `"other"`, 1), "", personalDocumentAbsent},
		{"changed after scan", item, file, strings.Replace(file, `"D"`, `"other"`, 1), personalDocumentAmbiguous},
		{"older than applicable mark", strings.Replace(item, "2026-01-02", "2025-12-31", 1), "", "", personalDocumentAmbiguous},
		{"duplicate command", item + "," + item, "", "", personalDocumentAmbiguous},
		{"outside mandate", strings.Replace(item, `"D"`, `"other"`, 1), "", "", personalDocumentAmbiguous},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads, writes := 0, 0
			client.Transport = indexTransport(func(req *http.Request) (*http.Response, error) {
				reads++
				var body string
				op := path.Base(req.URL.Path)
				if req.Method != "GET" && !(req.Method == "POST" && op == "_find") {
					writes++
					return nil, fmt.Errorf("unexpected %s", req.Method)
				}
				switch op {
				case "io-cozy-files", "io-cozy-sharings":
					body = `{"update_seq":"1-a","doc_count":2,"cluster":{"n":1}}`
				case "_find":
					body = `{"docs":[]}`
				case "_all_docs":
					body = fmt.Sprintf(`{"total_rows":2,"rows":[{"id":"a","doc":%s},{"id":"io.cozy.files.root-dir","doc":%s}]}`, tc.row, root)
				case consts.RootDirID:
					body = root
				case "a":
					body = tc.reread
				default:
					return nil, fmt.Errorf("unexpected %s", op)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			var selected *vfs.FileDoc
			var state personalDocumentState
			// Only this fixture supplies the grant. A read is not a successful write.
			h := personalEnsureConsumer{authorizedApplication: func(context.Context) (personalEnsureTarget, func(*Batch, *BatchItem) error, error) {
				return target, func(b *Batch, it *BatchItem) error {
					var err error
					state, selected, err = target.selectDocument(inst, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), b, it)
					if err != nil {
						return err
					}
					return errPersonalEnsureUnavailable
				}, nil
			}}
			delivery := amqp.Delivery{Exchange: rabbitmq.ExchangeDrive, RoutingKey: RoutingKeyBatch, Body: []byte(fmt.Sprintf(envelope, tc.items))}
			err := h.Handle(context.Background(), delivery)
			require.Zero(t, writes)
			if tc.want == personalDocumentAbsent {
				require.ErrorIs(t, err, errPersonalCreationUncoordinated)
				require.Equal(t, personalDocumentAbsent, state)
				require.Nil(t, selected)
				delivery.Redelivered = true
				err = h.Handle(context.Background(), delivery)
				require.ErrorIs(t, err, errPersonalCreationUncoordinated)
				require.Zero(t, writes)
				require.Nil(t, selected)
				return
			}
			if tc.row == "" {
				require.ErrorIs(t, err, errOutsidePersonalEnsureScope)
				require.Zero(t, reads)
				return
			}
			require.ErrorIs(t, err, errPersonalEnsureUnavailable)
			require.Equal(t, tc.want, state)
			if state == personalDocumentExisting {
				require.Equal(t, "a", selected.ID())
				require.Equal(t, "1-a", selected.Rev())
			} else {
				require.Nil(t, selected)
			}
		})
	}
}
