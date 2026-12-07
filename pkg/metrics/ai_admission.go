package metrics

import "github.com/prometheus/client_golang/prometheus"

// AIQuotaAdmissions counts the admission requests the stack makes to the quota
// service of the deployment, labelled by service detail (`cozy-stack.rag`,
// `cozy-stack.direct`, `cozy-stack.scribe-relay` or `cozy-stack.indexing`) and
// outcome.
var AIQuotaAdmissions = prometheus.NewCounterVec(
	prometheus.CounterOpts{
		Namespace: "ai",
		Subsystem: "admission",
		Name:      "requests_total",

		Help: `Number of admission requests to the AI quota service, labelled by service
detail and outcome: "admitted", "refused" or "error". An "error" is a request
the stack did not get a valid answer to in time, and let go on: the quota is
not applied while this count grows, so it is the one to alert on.`,
	},
	[]string{"service_detail", "outcome"},
)

func init() {
	prometheus.MustRegister(AIQuotaAdmissions)
}
