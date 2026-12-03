package vfsswift_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/model/vfs/vfsswift"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/ncw/swift/v2/swifttest"
	"github.com/stretchr/testify/require"
)

// noInitIndexer skips the CouchDB part of InitFs.
type noInitIndexer struct{ vfs.Indexer }

func (noInitIndexer) InitIndex() error { return nil }

func TestInitFsRetriesContainerCreate(t *testing.T) {
	config.UseTestFile(t)

	swiftSrv, err := swifttest.NewSwiftServer("localhost")
	require.NoError(t, err)
	t.Cleanup(func() { swiftSrv.Close() })
	require.NoError(t, config.InitSwiftConnection(config.Fs{
		URL: &url.URL{
			Scheme:   "swift",
			Host:     "localhost",
			RawQuery: "UserName=swifttest&Password=swifttest&AuthURL=" + url.QueryEscape(swiftSrv.AuthURL),
		},
	}))

	db := &writeContentAtPrefixer{domain: "initfs.retry.test", prefix: "initfsretrytest"}
	mutex := config.Lock().ReadWrite(db, "vfs-swiftv3-initfs-retry-test")
	sfs, err := vfsswift.NewV3(db, noInitIndexer{}, &writeContentAtDisk{}, mutex)
	require.NoError(t, err)
	container := sfs.(interface{ ContainerNames() map[string]string }).ContainerNames()["container"]

	// The first PUT gets no answer, as when the Swift proxy closes the connection.
	var puts atomic.Int32
	swiftSrv.SetOverride("/v1/AUTH_swifttest/"+container, func(w http.ResponseWriter, r *http.Request, rec *httptest.ResponseRecorder) {
		if r.Method == http.MethodPut && puts.Add(1) == 1 {
			if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				_ = conn.Close()
			}
			return
		}
		for k, v := range rec.Header() {
			w.Header()[k] = v
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
	})

	require.NoError(t, sfs.InitFs())
	require.Equal(t, int32(2), puts.Load())
	_, _, err = config.GetSwiftConnection().Container(context.Background(), container)
	require.NoError(t, err)
}
