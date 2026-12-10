package diagnostics

import (
	shared "github.com/Yui100901/docker-manager/sdk/diagnostics"
	"github.com/moby/moby/api/types/container"
)

type logDriverAvailability = shared.DriverAvailability

func inspectLogDriver(i container.InspectResponse) string { return shared.InspectLogDriver(i) }
func containerLogDriverAvailability(i container.InspectResponse) logDriverAvailability {
	return shared.LogAvailability(i)
}
func logDriverAvailabilityForDriver(d string) logDriverAvailability {
	return shared.DriverReadability(d)
}
