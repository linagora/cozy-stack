package rabbitmq

import "github.com/cozy/cozy-stack/model/instance"

// SeeNoEmailHolder makes the check of the handler of b2b.member.updated find
// no holder, as if another instance took the email after it, and returns the
// function that puts the check back.
func SeeNoEmailHolder() func() {
	emailHolders = func(string) ([]*instance.Instance, error) { return nil, nil }
	return func() { emailHolders = instance.FindByEmail }
}
