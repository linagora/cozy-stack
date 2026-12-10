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

	createOrgDrive := func(name string, files int) string {
		folderID := createRootDirectory(t, eOwner, name, env.acmeToken)
		for i := 0; i < files; i++ {
			createFile(t, eOwner, folderID, fmt.Sprintf("file-%d.txt", i), env.acmeToken)
		}
		recipient := createContact(t, env.acme, "Betty "+name, "betty-"+name+"@example.net")
		return eOwner.POST("/sharings/drives").
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(fmt.Sprintf(`{
				"data": {
					"type": "%s",
					"attributes": {"description": "%s", "folder_id": "%s"},
					"relationships": {
						"recipients": {"data": [{"id": "%s", "type": "%s"}]}
					}
				}
			}`, consts.Sharings, name, folderID, recipient.ID(), consts.Contacts))).
			Expect().Status(http.StatusCreated).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().Path("$.data.id").String().NotEmpty().Raw()
	}

	smallID := createOrgDrive("small", 1)
	bigID := createOrgDrive("big", 3)

	data := eOwner.GET("/sharings/drives/sizes").
		WithHeader("Authorization", "Bearer "+env.acmeToken).
		Expect().Status(http.StatusOK).
		JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
		Object().Value("data").Array()

	position := map[string]int{}
	for i, value := range data.Iter() {
		obj := value.Object()
		obj.Value("type").IsEqual(consts.Sharings)
		position[obj.Value("id").String().Raw()] = i
	}
	if position[bigID] > position[smallID] {
		t.Fatalf("the biggest drive should come first: %v", position)
	}

	big := data.Value(position[bigID]).Object().Value("attributes").Object()
	big.Value("description").IsEqual("big")
	big.Value("size").IsEqual("9")
	big.Value("members_count").IsEqual(1)

	small := data.Value(position[smallID]).Object().Value("attributes").Object()
	small.Value("size").IsEqual("3")
}
