package job

import (
	"bytes"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/json"

	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/keyring"
	"golang.org/x/crypto/nacl/box"
	"golang.org/x/crypto/nacl/secretbox"
)

// The message of a sendmail job holds secrets (passphrase reset link, magic
// link, 2FA code). The next release of the stack seals it in the stored job;
// this one opens a sealed message, so that it can run the jobs of a stack
// already upgraded. A clear message is a JSON object, a sealed one is a JSON
// string.
const encryptedWorker = "sendmail"

const nonceLen = 24

type plainJob Job

// messageKey derives the key of the sendmail messages from the credentials
// key pair. The accounts seal their credentials with this pair: a key of its
// own keeps the account routes from opening a sealed message. The instance
// prefix as salt keeps a message sealed on one instance from opening on another.
func messageKey(k *keyring.NACLKey, salt []byte) (*[32]byte, error) {
	var shared [32]byte
	box.Precompute(&shared, k.PublicKey(), k.PrivateKey())
	derived, err := hkdf.Key(sha256.New, shared[:], salt, "cozy-stack sendmail job message", 32)
	if err != nil {
		return nil, err
	}
	return (*[32]byte)(derived), nil
}

func isSealed(msg Message) bool {
	return bytes.HasPrefix(msg, []byte(`"`))
}

// UnmarshalJSON implements json.Unmarshaler. A message that cannot be opened
// (other keys, or a string pushed by a client) is kept as it is: the job stays
// listed, and the worker fails it as a message it cannot read.
func (j *Job) UnmarshalJSON(data []byte) error {
	if err := json.Unmarshal(data, (*plainJob)(j)); err != nil {
		return err
	}
	if j.WorkerType != encryptedWorker || !isSealed(j.Message) {
		return nil
	}
	k := config.GetKeyring().CredentialsDecryptorKey()
	var sealed []byte
	if k == nil || json.Unmarshal(j.Message, &sealed) != nil || len(sealed) < nonceLen {
		return nil
	}
	key, err := messageKey(k, []byte(j.DBPrefix()))
	if err != nil {
		return nil
	}
	var nonce [nonceLen]byte
	copy(nonce[:], sealed)
	if plain, ok := secretbox.Open(nil, sealed[nonceLen:], &nonce, key); ok {
		j.Message = plain
	}
	return nil
}
