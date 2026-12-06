package driveevents

import (
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/metadata"
	"github.com/stretchr/testify/assert"
)

func TestNobodyActsOnAnOrganizationInstance(t *testing.T) {
	org := &instance.Instance{Domain: "acme.example.net", OrgID: "acme", OIDCID: "acme"}
	assert.Nil(t, actorOfInstance(org))
	assert.Nil(t, actorOfInstance(&instance.Instance{Domain: "bob.example.net", OrgID: "acme"}))
}
func TestWrittenBy(t *testing.T) {
	now := time.Now()
	doc := &vfs.FileDoc{CozyMetadata: &vfs.FilesCozyMetadata{}}
	doc.CozyMetadata.UpdatedByApps = []*metadata.UpdatedByAppEntry{
		{Slug: "drive", Date: now},
		{Slug: "docs-side-service", Date: now.Add(-time.Hour)},
	}
	// The entry dated at the write, not the last of the list
	assert.Equal(t, "drive", writtenBy(doc, now))
	// A client that names no app: the latest entry is older than the write
	assert.Equal(t, "", writtenBy(doc, now.Add(time.Minute)))
	assert.Equal(t, "", writtenBy(&vfs.FileDoc{}, now))
}
