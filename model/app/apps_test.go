package app

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cozy/cozy-stack/model/feature"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExternalServiceURLFromFlags(t *testing.T) {
	config.UseTestFile(t)
	ins := &instance.Instance{Domain: "cozy.example.net"}
	const flagKey = "calendar_service_url"
	assert.Nil(t, ExternalServiceURLFromFlags(ins, "calendar", flagKey, nil))
	assert.Nil(t, ExternalServiceURLFromFlags(ins, "calendar", "", &feature.Flags{}))
	for _, tc := range []struct {
		name  string
		value interface{}
		want  string
	}{
		{"missing", nil, ""},
		{"not_a_string", true, ""},
		{"not_a_url", "not-a-url", ""},
		{"malformed", "https://%", ""},
		{"csp_separator", "https://x.example;sandbox", ""},
		{"scheme", "javascript://x", ""},
		{"userinfo", "https://u:p@calendar.external.test/", ""},
		{"cozy_host", "https://calendar.cozy.example.net/app/", ""},
		{"external", "https://calendar.external.test", "https://calendar.external.test"},
		{"path_prefix", "https://calendar.external.test/app/", "https://calendar.external.test/app/"},
		{"http_with_port", "http://localhost:3000/app/", "http://localhost:3000/app/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flags := &feature.Flags{M: map[string]interface{}{flagKey: tc.value}}
			got := ExternalServiceURLFromFlags(ins, "calendar", flagKey, flags)
			if tc.want == "" {
				assert.Nil(t, got)
			} else {
				require.NotNil(t, got)
				assert.Equal(t, tc.want, got.String())
			}
		})
	}
}

func TestFindRoute(t *testing.T) {
	manifest := &WebappManifest{}
	manifest.val.Routes = make(Routes)
	manifest.val.Routes["/foo"] = Route{Folder: "/foo", Index: "index.html"}
	manifest.val.Routes["/foo/bar"] = Route{Folder: "/bar", Index: "index.html"}
	manifest.val.Routes["/foo/qux"] = Route{Folder: "/qux", Index: "index.html"}
	manifest.val.Routes["/public"] = Route{Folder: "/public", Index: "public.html", Public: true}
	manifest.val.Routes["/admin"] = Route{Folder: "/admin", Index: "admin.html"}
	manifest.val.Routes["/admin/special"] = Route{Folder: "/special", Index: "admin.html"}

	ctx, rest := manifest.FindRoute("/admin")
	assert.Equal(t, "/admin", ctx.Folder)
	assert.Equal(t, "admin.html", ctx.Index)
	assert.Equal(t, false, ctx.Public)
	assert.Equal(t, "", rest)

	ctx, rest = manifest.FindRoute("/public/")
	assert.Equal(t, "/public", ctx.Folder)
	assert.Equal(t, "public.html", ctx.Index)
	assert.Equal(t, true, ctx.Public)
	assert.Equal(t, "", rest)

	ctx, rest = manifest.FindRoute("/public")
	assert.Equal(t, "/public", ctx.Folder)
	assert.Equal(t, "", rest)

	ctx, rest = manifest.FindRoute("/public/app.js")
	assert.Equal(t, "/public", ctx.Folder)
	assert.Equal(t, "app.js", rest)

	ctx, rest = manifest.FindRoute("/foo/admin/special")
	assert.Equal(t, "/foo", ctx.Folder)
	assert.Equal(t, "admin/special", rest)

	ctx, rest = manifest.FindRoute("/admin/special/foo")
	assert.Equal(t, "/special", ctx.Folder)
	assert.Equal(t, "foo", rest)

	ctx, rest = manifest.FindRoute("/foo/bar.html")
	assert.Equal(t, "/foo", ctx.Folder)
	assert.Equal(t, "bar.html", rest)

	ctx, rest = manifest.FindRoute("/foo/baz")
	assert.Equal(t, "/foo", ctx.Folder)
	assert.Equal(t, "baz", rest)

	ctx, rest = manifest.FindRoute("/foo/bar")
	assert.Equal(t, "/bar", ctx.Folder)
	assert.Equal(t, "", rest)

	ctx, _ = manifest.FindRoute("/")
	assert.Equal(t, "", ctx.Folder)
}

func TestNoRegression217(t *testing.T) {
	var man WebappManifest
	man.val.Routes = make(Routes)
	man.val.Routes["/"] = Route{
		Folder: "/",
		Index:  "index.html",
		Public: false,
	}

	ctx, rest := man.FindRoute("/any/path")
	assert.Equal(t, "/", ctx.Folder)
	assert.Equal(t, "any/path", rest)
}

func TestFindIntent(t *testing.T) {
	var man WebappManifest
	found := man.FindIntent("PICK", "io.cozy.files")
	assert.Nil(t, found)

	man.val.Intents = []Intent{
		{
			Action: "PICK",
			Types:  []string{"io.cozy.contacts", "io.cozy.calendars"},
			Href:   "/pick",
		},
		{
			Action: "OPEN",
			Types:  []string{"io.cozy.files", "image/gif"},
			Href:   "/open",
		},
		{
			Action: "EDIT",
			Types:  []string{"image/*"},
			Href:   "/open",
		},
	}
	found = man.FindIntent("PICK", "io.cozy.files")
	assert.Nil(t, found)
	found = man.FindIntent("OPEN", "io.cozy.contacts")
	assert.Nil(t, found)
	found = man.FindIntent("PICK", "io.cozy.contacts")
	assert.NotNil(t, found)
	assert.Equal(t, "PICK", found.Action)
	found = man.FindIntent("OPEN", "io.cozy.files")
	assert.NotNil(t, found)
	assert.Equal(t, "OPEN", found.Action)
	found = man.FindIntent("open", "io.cozy.files")
	assert.NotNil(t, found)
	assert.Equal(t, "OPEN", found.Action)

	found = man.FindIntent("OPEN", "image/gif")
	assert.NotNil(t, found)
	assert.Equal(t, "OPEN", found.Action)
	found = man.FindIntent("EDIT", "image/gif")
	assert.NotNil(t, found)
	assert.Equal(t, "EDIT", found.Action)

	man.val.Intents = []Intent{
		{
			Action: "PICK",
			Href:   "/pick",
		},
	}
	found = man.FindIntent("PICK", "io.cozy.files")
	assert.Nil(t, found)
}

func Test_GetBySlug(t *testing.T) {
	t.Run("with an invalid appType", func(t *testing.T) {
		man, err := GetBySlug(nil, "some-slug", consts.AppType(0))
		assert.Nil(t, man)
		assert.ErrorIs(t, err, ErrInvalidAppType)
	})
}

func TestKonnManifestSourceSurvivesReload(t *testing.T) {
	// "ſ" folds to "s" when decoding JSON, and "ſource" sorts after "source".
	pkg := `{"slug": "k", "ſource": "registry://k/stable"}`
	var old KonnManifest
	require.NoError(t, json.Unmarshal([]byte(`{}`), &old))
	man, err := old.ReadManifest(strings.NewReader(pkg), "k", "git://example.org/k.git")
	require.NoError(t, err)
	b, err := json.Marshal(man)
	require.NoError(t, err)
	var reloaded KonnManifest
	require.NoError(t, json.Unmarshal(b, &reloaded))
	assert.Equal(t, "git://example.org/k.git", reloaded.Source())
}

func TestManifestLookAlikeKeysAreDropped(t *testing.T) {
	// "ſ" (long s) and "K" (Kelvin sign) fold to "s" and "k" when Go decodes
	// JSON into a struct, and these keys sort after the exact ones.
	pkg := `{"permiſſions": {"all": {"type": "*"}},
		"permissions": {"files": {"type": "io.cozy.files"}},
		"ſlug": "drive", "ſtate": "installed", "verſion": "0.0.1",
		"ſource": "file:///tmp/x", "chec\u212asum": "bad", "name": "Mine"}`
	for _, old := range []Manifest{&WebappManifest{}, &KonnManifest{}} {
		require.NoError(t, json.Unmarshal([]byte(`{}`), old))
		man, err := old.ReadManifest(strings.NewReader(pkg), "mine", "registry://mine/stable")
		require.NoError(t, err)
		man.SetState(Ready)
		man.SetVersion("1.0.0")
		man.SetChecksum("abc")
		b, err := json.Marshal(man)
		require.NoError(t, err)

		reloaded := old.Clone().(Manifest)
		require.NoError(t, json.Unmarshal(b, reloaded))
		assert.Equal(t, "mine", reloaded.Slug())
		assert.Equal(t, State(Ready), reloaded.State())
		assert.Equal(t, "1.0.0", reloaded.Version())
		assert.Equal(t, "abc", reloaded.Checksum())
		assert.Equal(t, "registry://mine/stable", reloaded.Source())
		assert.Equal(t, "Mine", reloaded.Name())
		require.Len(t, reloaded.Permissions(), 1)
		assert.Equal(t, "io.cozy.files", reloaded.Permissions()[0].Type)
		again, err := json.Marshal(reloaded)
		require.NoError(t, err)
		assert.NotContains(t, string(again), "ſ")
	}
}

// failingCopier fails the test as soon as an installer starts to copy files.
type failingCopier struct{ t *testing.T }

func (c failingCopier) Exist(_, _, _ string) (bool, error) {
	c.t.Fatal("the app served from a directory is installed again")
	return false, nil
}
func (c failingCopier) Start(_, _, _ string) (bool, error) {
	c.t.Fatal("the app served from a directory is installed again")
	return false, nil
}
func (c failingCopier) Copy(os.FileInfo, io.Reader) error { return nil }
func (c failingCopier) Abort() error                      { return nil }
func (c failingCopier) Commit() error                     { return nil }

func TestLazyUpdateSkipsAppsDir(t *testing.T) {
	config.UseTestFile(t)
	dir := t.TempDir()
	manifest := `{"slug": "lazy-mini", "type": "webapp", "version": "1.0.0", "permissions": {}}`
	require.NoError(t, os.WriteFile(filepath.Join(dir, WebappManifestName), []byte(manifest), 0o600))
	SetupAppsDir(map[string]string{"lazy-mini": dir})
	t.Cleanup(func() { delete(appsdir, "lazy-mini") })

	inst := &instance.Instance{Domain: "lazy-mini.example", Prefix: "lazy-mini"}
	man, err := GetWebappBySlug(inst, "lazy-mini")
	require.NoError(t, err)
	assert.Same(t, Manifest(man), DoLazyUpdate(inst, man, failingCopier{t}, nil))
}
