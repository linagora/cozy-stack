package sharings_test

import (
	"github.com/cozy/cozy-stack/pkg/config/config"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/web/files"
	"github.com/cozy/cozy-stack/web/middlewares"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
)

// Only the kind of token says who makes a request: nothing is assumed to be
// the owner's.
func TestTheGestureOfARequestIsTheOneOfItsToken(t *testing.T) {
	config.UseTestFile(t)
	for typ, by := range map[string]string{
		permission.TypeWebapp: vfs.ByOwner, permission.TypeOauth: vfs.ByOwner, permission.TypeCLI: vfs.ByOwner,
		permission.TypeShareByLink: vfs.ByLink, permission.TypeSharePreview: vfs.ByLink,
		permission.TypeShareInteract: vfs.ByOther, permission.TypeKonnector: vfs.ByOther, permission.TypeRegister: vfs.ByOther, "new": vfs.ByOther,
	} {
		c := echo.New().NewContext(nil, nil)
		middlewares.ForcePermission(c, &permission.Permission{Type: typ})
		assert.Equal(t, vfs.Gesture{By: by}, files.GestureOf(c), typ)
		middlewares.SetAuthor(c, &middlewares.Author{Instance: "https://bob.example", Email: "bob@example.net"})
		assert.Equal(t, vfs.ByMember, files.GestureOf(c).By, typ)
	}
	// Without a token, nobody is named
	c := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/", nil), httptest.NewRecorder())
	middlewares.SetInstance(c, &instance.Instance{Domain: "alice.example"})
	assert.Equal(t, vfs.Gesture{}, files.GestureOf(c))
}

func TestDormantGestureDoesNotResolvePermissions(t *testing.T) {
	config.UseTestFile(t)
	cfg := config.GetConfig()
	saved := cfg.PointerMimes
	defer func() { cfg.PointerMimes = saved }()
	cfg.PointerMimes = nil
	assert.Equal(t, vfs.Gesture{}, files.GestureOf(nil))
}
