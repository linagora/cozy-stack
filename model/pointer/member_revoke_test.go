package pointer

import (
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/stretchr/testify/require"
)

// Trashing the root of a single-file drive revokes it: each member is told
// removed, so the side service takes the documents of the drive from them.
func TestTheTrashOfASingleFileDriveRootTellsItsMembersRemoved(t *testing.T) {
	inst := pointerInstance(t)
	conf := config.GetConfig()
	senders := conf.PointerSenders
	conf.PointerSenders = []config.PointerSender{testSenderConfig}
	t.Cleanup(func() { conf.PointerSenders = senders })
	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", time.Now().Add(-time.Hour).UTC()))))
	file := livePointer(t, inst, "doc")
	s := &sharing.Sharing{Drive: true, Owner: true, Active: true, Description: "Plan",
		Members: []sharing.Member{
			{Status: sharing.MemberStatusOwner, Instance: inst.PageURL("", nil), Email: "alice@example.com"},
			{Status: sharing.MemberStatusReady, Instance: "https://bob.example.net", Email: "bob@example.com"},
		},
		Credentials: []sharing.Credentials{{}},
		Rules:       []sharing.Rule{{Title: "Plan", DocType: consts.Files, Values: []string{file.ID()}}}}
	_, err := s.Create(inst)
	require.NoError(t, err)

	require.NoError(t, deliver(batchOf(commandOf(inst, OpTrash, "doc", time.Now().UTC(), `,"scope":"drive"`))))
	var removed []*memberData
	for _, e := range memberEvents(t, inst) {
		if e.Type == rabbitmq.RoutingKeyDriveMemberRemoved {
			removed = append(removed, e.Member)
		}
	}
	require.Len(t, removed, 1)
	require.Equal(t, "https://bob.example.net", removed[0].Member)
	require.Equal(t, "bob@example.com", removed[0].Email)
	_, sent := published(t, inst)
	require.Equal(t, 1, sent, "the revocation deletes the drive: the job publishes still")
}
