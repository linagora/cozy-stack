package rabbitmq_test

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The queue of cozy.example.yaml bound to each routing key has a handler: a
// queue without one is skipped, and its messages pile up unread.
func TestTheQueuesOfTheExampleConfigHaveAHandler(t *testing.T) {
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

	for _, key := range []string{rabbitmq.RoutingKeyB2BMemberUpdated} {
		var bound []config.RabbitExchange
		for _, e := range exchanges {
			for _, q := range e.Queues {
				if slices.Contains(q.Bindings, key) {
					bound = append(bound, config.RabbitExchange{Name: e.Name, Kind: e.Kind, Queues: []config.RabbitQueue{q}})
				}
			}
		}
		require.Len(t, bound, 1, key)
		specs := new(rabbitmq.RabbitMQService).BuildExchangeSpecs(bound)
		assert.Len(t, specs[0].Queues, 1, "the queue %s is consumed", bound[0].Queues[0].Name)
	}
}
