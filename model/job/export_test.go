package job

import (
	"crypto/rand"
	"encoding/json"

	"github.com/cozy/cozy-stack/pkg/config/config"
	"golang.org/x/crypto/nacl/secretbox"
)

// SealMessage seals a sendmail message as the next release of the stack will
// store it.
func SealMessage(prefix string, msg Message) (Message, error) {
	key, err := messageKey(config.GetKeyring().CredentialsEncryptorKey(), []byte(prefix))
	if err != nil {
		return nil, err
	}
	var nonce [nonceLen]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	return json.Marshal(secretbox.Seal(nonce[:], msg, &nonce, key))
}
