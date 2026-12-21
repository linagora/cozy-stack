package metrics

import "github.com/prometheus/client_golang/prometheus"

// SharingRequests counts the requests that the instances of a sharing send to
// each other, labelled by route.
var SharingRequests = prometheus.NewCounterVec(
	prometheus.CounterOpts{
		Namespace: "sharing",
		Name:      "requests_total",
		Help:      "Requests between the instances of a sharing, labelled by route",
	},
	[]string{"route"},
)

// SharingConflicts counts the write conflicts on sharing documents, in the
// writes that retry them.
var SharingConflicts = prometheus.NewCounter(
	prometheus.CounterOpts{
		Namespace: "sharing",
		Name:      "conflicts_total",
		Help:      "Write conflicts on sharing documents, in the writes that retry them",
	},
)

func init() {
	prometheus.MustRegister(SharingRequests, SharingConflicts)
}
