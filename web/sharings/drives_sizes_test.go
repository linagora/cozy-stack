package sharings_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/gavv/httpexpect/v2"
)

func TestListOrgDriveSizes(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	const orgSlug = "sizes-org"

	env := setupSharedDrivesEnvWithOwnerOptions(t, &lifecycle.Options{
		Domain:     orgSlug + ".example.net",
		OrgID:      orgSlug,
		Email:      "owner@example.net",
		PublicName: "Owner",
	})
	eOwner, _, _ := env.createClients(t)

	createOrgDrive := func(name string, files int) (string, string) {
		recipients := []RecipientInfo{{Name: "Betty " + name, Email: "betty-" + name + "@example.net"}}
		sharingID, rootID, _ := createSharedDrive(t, DriveCreationMethodFromFolder,
			env.acme, env.acmeToken, env.tsA.URL, name, name, recipients)
		for i := 0; i < files; i++ {
			createFile(t, eOwner, rootID, fmt.Sprintf("file-%d.txt", i), env.acmeToken)
		}
		return sharingID, rootID
	}

	smallID, _ := createOrgDrive("small", 1)
	bigID, _ := createOrgDrive("big", 3)
	trashedID, trashedRootID := createOrgDrive("trashed", 2)

	eOwner.DELETE("/files/"+trashedRootID).
		WithHeader("Authorization", "Bearer "+env.acmeToken).
		Expect().Status(http.StatusOK)
	eOwner.DELETE("/sharings/"+smallID+"/recipients/1").
		WithHeader("Authorization", "Bearer "+env.acmeToken).
		Expect().Status(http.StatusNoContent)

	data := eOwner.GET("/sharings/drives/sizes").
		WithHeader("Authorization", "Bearer "+env.acmeToken).
		Expect().Status(http.StatusOK).
		JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
		Object().Value("data").Array()

	// The legacy drive of the env and the trashed one are not listed.
	data.Length().IsEqual(2)
	for _, value := range data.Iter() {
		obj := value.Object()
		obj.Value("type").IsEqual(consts.SharingsSizes)
		obj.Value("id").NotEqual(env.firstSharingID)
		obj.Value("id").NotEqual(trashedID)
	}

	big := data.Value(0).Object()
	big.Value("id").IsEqual(bigID)
	big.Path("$.attributes.description").IsEqual("big")
	big.Path("$.attributes.size").IsEqual("9")
	big.Path("$.attributes.recipients_count").IsEqual(1)

	small := data.Value(1).Object()
	small.Value("id").IsEqual(smallID)
	small.Path("$.attributes.size").IsEqual("3")
	small.Path("$.attributes.recipients_count").IsEqual(0)

	tagsToken := generateAppToken(env.acme, "tags-app", "io.cozy.tags")
	eOwner.GET("/sharings/drives/sizes").
		WithHeader("Authorization", "Bearer "+tagsToken).
		Expect().Status(http.StatusForbidden)
}
