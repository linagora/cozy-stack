package rabbitmq

import (
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/logger"
	"github.com/cozy/cozy-stack/pkg/messaging"
)

var log = logger.WithNamespace("rabbitmq")

// Service handles all the interactions with RabbitMQ
//
// Several implementations exist:
// - [RabbitMQService] interacts with the RabbitMQ nodes
// - [NoopService] when no config is setup
type Service interface {
	messaging.Publisher
	StartManagers() ([]*RabbitMQManager, error)
}

// Init wires instance patches into the consumers when RabbitMQ is enabled.
func Init(cfg config.RabbitMQ, patch lifecycle.PatchFunc) (Service, error) {
	if !cfg.Enabled || cfg.Nodes == nil {
		return new(NoopService), nil
	}

	return NewService(cfg, patch)
}
