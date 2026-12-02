package files

import (
	"net/url"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/cozy/cozy-stack/web/errors"
	"github.com/cozy/cozy-stack/web/middlewares"
	"github.com/gavv/httpexpect/v2"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAClientCannotWriteThePointerMetadata(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	require.NoError(t, loadLocale())
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	config.GetConfig().Fs.URL = &url.URL{Scheme: "file", Host: "localhost", Path: t.TempDir()}
	inst := setup.GetTestInstance()
	_, token := setup.GetTestClient(consts.Files)
	ts := setup.GetTestServer("/files", Routes, func(r *echo.Echo) *echo.Echo {
		r.Use(middlewares.Secure(&middlewares.SecureConfig{CSPDefaultSrc: []middlewares.CSPSource{middlewares.CSPSrcSelf}}))
		return r
	})
	ts.Config.Handler.(*echo.Echo).HTTPErrorHandler = errors.ErrorHandler
	t.Cleanup(ts.Close)
	e := testutils.CreateTestClient(t, ts.URL)

	upload := func(name, metadata string) string {
		req := e.POST("/files/").WithQuery("Name", name).WithQuery("Type", "file").
			WithHeader("Content-Type", "text/plain").WithHeader("Authorization", "Bearer "+token).WithBytes([]byte("foo"))
		if metadata != "" {
			req = req.WithQuery("Metadata", metadata)
		}
		return req.Expect().Status(201).JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().Path("$.data.id").String().NotEmpty().Raw()
	}
	metadataOf := func(id string) vfs.Metadata {
		t.Helper()
		f, err := inst.VFS().FileByID(id)
		require.NoError(t, err)
		return f.Metadata
	}
	pointer := func(name string) string {
		doc, err := vfs.NewFileDoc(name, consts.RootDirID, 3, nil, "text/plain", "text", time.Now(), false, false, false, nil)
		require.NoError(t, err)
		doc.Metadata = vfs.Metadata{vfs.MetadataExternalID: "doc-1", "externalRole": "owner", "externalAsOf": "2026-11-27T10:00:00Z"}
		f, err := inst.VFS().CreateFile(doc, nil)
		require.NoError(t, err)
		_, err = f.Write([]byte("foo"))
		require.NoError(t, err)
		require.NoError(t, f.Close())
		return doc.ID()
	}
	forged := `{"externalId":"someone-elses","externalRole":"owner","externalAsOf":"2030-01-01T00:00:00Z","externalCopyOf":"x","kept":"yes"}`
	patch := func(id, metadata string) {
		e.PATCH("/files/"+id).WithHeader("Content-Type", "application/json").WithHeader("Authorization", "Bearer "+token).
			WithBytes([]byte(`{"data":{"type":"file","id":"` + id + `","attributes":{"metadata":` + metadata + `}}}`)).
			Expect().Status(200)
	}

	t.Run("AnUploadDropsThePointerKeys", func(t *testing.T) {
		meta := metadataOf(upload("forged.txt", forged))
		assert.Equal(t, "yes", meta["kept"])
		for _, key := range []string{vfs.MetadataExternalID, "externalRole", "externalAsOf", vfs.MetadataExternalCopyOf} {
			assert.NotContains(t, meta, key)
		}
	})

	t.Run("APatchDoesNotMakeAFileAPointer", func(t *testing.T) {
		id := upload("plain.txt", "")
		patch(id, forged)
		meta := metadataOf(id)
		assert.Equal(t, "yes", meta["kept"])
		assert.NotContains(t, meta, vfs.MetadataExternalID)
		assert.NotContains(t, meta, vfs.MetadataExternalCopyOf)
	})

	t.Run("APatchOfTheMetadataKeepsThePointerKeys", func(t *testing.T) {
		id := pointer("pointer.txt")
		patch(id, forged)
		meta := metadataOf(id)
		assert.Equal(t, "doc-1", meta[vfs.MetadataExternalID])
		assert.Equal(t, "owner", meta["externalRole"])
		assert.Equal(t, "2026-11-27T10:00:00Z", meta["externalAsOf"])
		assert.NotContains(t, meta, vfs.MetadataExternalCopyOf)
		assert.Equal(t, "yes", meta["kept"])
		patch(id, `{"other":1}`)
		meta = metadataOf(id)
		assert.Equal(t, "doc-1", meta[vfs.MetadataExternalID], "a patch that sends no pointer key does not erase them")
	})

	t.Run("AnOverwriteKeepsThePointerKeys", func(t *testing.T) {
		id := pointer("overwritten.txt")
		e.PUT("/files/"+id).WithQuery("Metadata", forged).WithHeader("Content-Type", "text/plain").WithHeader("Authorization", "Bearer "+token).
			WithBytes([]byte("bar")).Expect().Status(200)
		meta := metadataOf(id)
		assert.Equal(t, "doc-1", meta[vfs.MetadataExternalID])
		assert.Equal(t, "2026-11-27T10:00:00Z", meta["externalAsOf"])
		plain := upload("plain-overwritten.txt", "")
		e.PUT("/files/"+plain).WithQuery("Metadata", forged).WithHeader("Content-Type", "text/plain").WithHeader("Authorization", "Bearer "+token).
			WithBytes([]byte("bar")).Expect().Status(200)
		assert.NotContains(t, metadataOf(plain), vfs.MetadataExternalID)
	})

	t.Run("ANewVersionKeepsThePointerKeysAndTakesNoOther", func(t *testing.T) {
		id := pointer("versioned.txt")
		e.POST("/files/"+id+"/versions").WithHeader("Content-Type", "application/vnd.api+json").WithHeader("Authorization", "Bearer "+token).
			WithBytes([]byte(`{"data":{"type":"io.cozy.files.metadata","attributes":` + forged + `}}`)).Expect().Status(200)
		meta := metadataOf(id)
		assert.Equal(t, "doc-1", meta[vfs.MetadataExternalID])
		assert.NotContains(t, meta, vfs.MetadataExternalCopyOf)
		plain := upload("plain-versioned.txt", "")
		e.POST("/files/"+plain+"/versions").WithHeader("Content-Type", "application/vnd.api+json").WithHeader("Authorization", "Bearer "+token).
			WithBytes([]byte(`{"data":{"type":"io.cozy.files.metadata","attributes":` + forged + `}}`)).Expect().Status(200)
		assert.NotContains(t, metadataOf(plain), vfs.MetadataExternalID)
	})

	t.Run("AFolderCarriesNoPointerKeys", func(t *testing.T) {
		secret := e.POST("/files/upload/metadata").WithHeader("Content-Type", "application/json").WithHeader("Authorization", "Bearer "+token).
			WithBytes([]byte(`{"data":{"type":"io.cozy.files.metadata","attributes":` + forged + `}}`)).
			Expect().Status(201).JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().Path("$.data.id").String().NotEmpty().Raw()
		dirID := e.POST("/files/").WithQuery("Name", "forged-dir").WithQuery("Type", "directory").WithQuery("MetadataID", secret).
			WithHeader("Authorization", "Bearer "+token).
			Expect().Status(201).JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().Path("$.data.id").String().NotEmpty().Raw()
		dirMetadata := func() vfs.Metadata {
			t.Helper()
			d, err := inst.VFS().DirByID(dirID)
			require.NoError(t, err)
			return d.Metadata
		}
		meta := dirMetadata()
		assert.Equal(t, "yes", meta["kept"])
		assert.NotContains(t, meta, "externalId")
		assert.NotContains(t, meta, "externalCopyOf")

		patch(dirID, forged)
		meta = dirMetadata()
		assert.Equal(t, "yes", meta["kept"])
		for _, key := range []string{"externalId", "externalRole", "externalAsOf", "externalCopyOf"} {
			assert.NotContains(t, meta, key)
		}
	})

	t.Run("ThePersonCopyOfARealPointerIsMarked", func(t *testing.T) {
		id := pointer("copied.txt")
		copyID := e.POST("/files/"+id+"/copy").WithHeader("Authorization", "Bearer "+token).
			Expect().Status(201).JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().Path("$.data.id").String().NotEmpty().Raw()
		meta := metadataOf(copyID)
		assert.Equal(t, "doc-1", meta[vfs.MetadataExternalID])
		assert.Equal(t, id, meta[vfs.MetadataExternalCopyOf])
	})
}
