package diagnostics

import (
	shared "github.com/Yui100901/docker-manager/sdk/diagnostics"
	"github.com/moby/moby/api/types/container"
)

type logDriverAvailability = shared.DriverAvailability

func containerLogDriverAvailability(i container.InspectResponse) logDriverAvailability {
	return shared.LogAvailability(i)
}
