package rabbitmq_test

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/cozy/cozy-stack/tests/testutils"
	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTheDeletedUsersQueueOfTheExampleConfigHasAHandler(t *testing.T) {
	raw, err := os.ReadFile("../../cozy.example.yaml")
	require.NoError(t, err)
	// The other sections are templates, rendered by config.Setup only.
	var section []string
	for _, line := range strings.Split(string(raw), "\n") {
		top := line != "" && line[0] != ' ' && line[0] != '#'
		if top && len(section) > 0 {
			break
		}
		if strings.HasPrefix(line, "rabbitmq:") || len(section) > 0 {
			section = append(section, line)
		}
	}
	v := viper.New()
	v.SetConfigType("yaml")
	require.NoError(t, v.ReadConfig(strings.NewReader(strings.Join(section, "\n"))))
	var exchanges []config.RabbitExchange
	require.NoError(t, v.UnmarshalKey("rabbitmq.exchanges", &exchanges))

	var bound []config.RabbitExchange
	for _, e := range exchanges {
		for _, q := range e.Queues {
			if slices.Contains(q.Bindings, rabbitmq.RoutingKeyB2BUserDeleted) {
				bound = append(bound, config.RabbitExchange{Name: e.Name, Kind: e.Kind, Queues: []config.RabbitQueue{q}})
			}
		}
	}
	require.Len(t, bound, 1)
	specs := new(rabbitmq.RabbitMQService).BuildExchangeSpecs(bound)
	assert.Len(t, specs[0].Queues, 1, "the queue %s is consumed", bound[0].Queues[0].Name)
}

func TestTheDeletionOfTheLastUserOfAnOrganizationIsAcked(t *testing.T) {
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)

	body := fmt.Sprintf(`{"workplaceFqdn":"gone-%d.example","internalEmail":"alice@example.com","organizationId":"org-gone-%d","domain":"example.com","reasonCode":"organization_deleted"}`,
		time.Now().UnixNano(), time.Now().UnixNano())
	err := rabbitmq.NewUserDeletedHandler().Handle(testCtx(t), amqp.Delivery{Body: []byte(body)})
	assert.NoError(t, err, "the instances of the organization are destroyed already")
}

// The deletion is kept: it goes back, then to the dead letters.
func TestTheDeletionOfAUserOfAnUnknownOrganizationGoesBack(t *testing.T) {
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)

	body := fmt.Sprintf(`{"workplaceFqdn":"elsewhere-%d.example","internalEmail":"alice@example.com","organizationId":"org-elsewhere-%d","domain":"example.com","reasonCode":"member_deleted"}`,
		time.Now().UnixNano(), time.Now().UnixNano())
	err := rabbitmq.NewUserDeletedHandler().Handle(testCtx(t), amqp.Delivery{Body: []byte(body)})
	require.Error(t, err)
	assert.NotErrorIs(t, err, rabbitmq.ErrMalformed)
}
