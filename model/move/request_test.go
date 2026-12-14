package move

import (
	"testing"

	"github.com/cozy/cozy-stack/model/oauth"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

func TestSourceCodeIsSingleUse(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance()

	access, err := oauth.CreateAccessCode(inst, &oauth.Client{ClientID: SourceClientID}, consts.ExportsRequests, "")
	require.NoError(t, err)

	require.NoError(t, checkSourceCode(inst, access.Code))
	require.ErrorIs(t, checkSourceCode(inst, access.Code), permission.ErrInvalidToken)
}

func TestSourceTokenNeedsTheMoveScope(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance()
	config.GetConfig().Move.URL = "https://move.example.net"

	client, err := CreateRequestClient(inst)
	require.NoError(t, err)
	client.CouchID = client.ClientID
	creds := func(scope string) RequestCredentials {
		token, err := client.CreateJWT(inst, consts.AccessTokenAudience, scope)
		require.NoError(t, err)
		return RequestCredentials{ClientID: client.ClientID, ClientSecret: client.ClientSecret, Token: token}
	}

	// A sharing peer or any connected app holds such a token.
	require.ErrorIs(t, checkSourceToken(inst, creds(consts.Sharings+":ALL:abc")), permission.ErrInvalidToken)
	require.ErrorIs(t, checkSourceToken(inst, creds(consts.Files)), permission.ErrInvalidToken)
	require.NoError(t, checkSourceToken(inst, creds(MoveScope)))
}
