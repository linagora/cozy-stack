package job_test

import (
	"encoding/base64"
	"encoding/json"
	"testing"

	"github.com/cozy/cozy-stack/model/account"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSealedSendmailMessageIsRead(t *testing.T) {
	config.UseTestFile(t)
	msg := job.Message(`{"template_values":{"PassphraseResetLink":"https://cozy.example/?token=s3cret"}}`)
	sealed, err := job.SealMessage("alice", msg)
	require.NoError(t, err)
	assert.NotContains(t, string(sealed), "s3cret")

	read := func(t *testing.T, worker, prefix string, message job.Message) job.Message {
		doc, err := json.Marshal(map[string]interface{}{"worker": worker, "prefix": prefix, "message": message})
		require.NoError(t, err)
		var j job.Job
		require.NoError(t, json.Unmarshal(doc, &j))
		return j.Message
	}

	t.Run("A sealed message is opened", func(t *testing.T) {
		assert.JSONEq(t, string(msg), string(read(t, "sendmail", "alice", sealed)))
	})

	t.Run("A message in clear is read", func(t *testing.T) {
		assert.JSONEq(t, string(msg), string(read(t, "sendmail", "alice", msg)))
	})

	t.Run("A message that cannot be opened is kept as it is", func(t *testing.T) {
		blob, err := json.Marshal(make([]byte, 48))
		require.NoError(t, err)
		assert.Equal(t, string(blob), string(read(t, "sendmail", "alice", blob)))
	})

	t.Run("A message sealed for another instance is not opened", func(t *testing.T) {
		assert.Equal(t, string(sealed), string(read(t, "sendmail", "bob", sealed)))
	})

	t.Run("The message of the other workers is not opened", func(t *testing.T) {
		assert.Equal(t, string(sealed), string(read(t, "thumbnail", "alice", sealed)))
	})

	t.Run("The account credentials routes cannot open it", func(t *testing.T) {
		var box []byte
		require.NoError(t, json.Unmarshal(sealed, &box))
		_, err := account.DecryptCredentialsData(base64.StdEncoding.EncodeToString(append([]byte("nacl"), box...)))
		assert.Error(t, err)
	})
}
