package pointer

import (
	"context"
	"fmt"
	"testing"

	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/stretchr/testify/require"
)

// TestDescribeDrive met no_usable_index on the 3.2.3 job of the CI: the
// describe waits for a new index like the other lookups.
func TestDescribeWaitsForANewIndex(t *testing.T) {
	inst := pointerInstance(t)
	s, _ := ownedDrive(t, inst)
	refusals := 3
	refuseIndex(t, &refusals)

	err := testHandler.Handle(context.Background(), amqp.Delivery{RoutingKey: RoutingKeyDescribe, UserId: testSender,
		Body: fmt.Appendf(nil, `{"instance":%q,"sharing_id":%q}`, inst.Domain, s.SID)})
	// No pointer of the sender in the drive, and no error of CouchDB.
	require.ErrorIs(t, err, rabbitmq.ErrMalformed)
	require.Zero(t, refusals)
}
