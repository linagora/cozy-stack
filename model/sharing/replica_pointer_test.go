package sharing

import (
	"github.com/cozy/cozy-stack/pkg/config/config"
	"testing"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/stretchr/testify/assert"
)

func TestAFolderTakesNoPointerKeysFromAPeer(t *testing.T) {
	config.UseTestFile(t)
	dir := &vfs.DirDoc{}
	copySafeFieldsToDir(map[string]interface{}{"metadata": map[string]interface{}{"externalId": "forged", "externalCopyOf": "x", "other": "kept"}}, dir)
	assert.NotContains(t, dir.Metadata, "externalId")
	assert.NotContains(t, dir.Metadata, "externalCopyOf")
	assert.Equal(t, "kept", dir.Metadata["other"])
}

func TestAPeerCannotWritePointerMetadataInAnOriginal(t *testing.T) {
	config.UseTestFile(t)
	sent := &vfs.FileDoc{Metadata: vfs.Metadata{
		"externalId": "forged", "externalRole": "owner", "externalAsOf": "2030-01-01T00:00:00Z", "externalCopyOf": "x", "other": "kept",
	}}

	t.Run("OnTheInstanceOfTheOwner", func(t *testing.T) {
		original := &vfs.FileDoc{Metadata: vfs.Metadata{"externalId": "real", "externalRole": "reader"}}
		copySafeFieldsToFile(sent, original, false)
		assert.Equal(t, "real", original.Metadata["externalId"])
		assert.Equal(t, "reader", original.Metadata["externalRole"])
		assert.NotContains(t, original.Metadata, "externalAsOf")
		assert.NotContains(t, original.Metadata, "externalCopyOf")
		assert.Equal(t, "kept", original.Metadata["other"])

		plain := &vfs.FileDoc{}
		copySafeFieldsToFile(sent, plain, false)
		assert.NotContains(t, plain.Metadata, "externalId", "a file that is no pointer does not become one")
		assert.Equal(t, "kept", plain.Metadata["other"])
	})

	t.Run("ARecipientKeepsTheKeysOfItsReplica", func(t *testing.T) {
		replica := &vfs.FileDoc{}
		copySafeFieldsToFile(sent, replica, true)
		assert.Equal(t, "forged", replica.Metadata["externalId"])
		assert.Equal(t, "owner", replica.Metadata["externalRole"])
	})
}
