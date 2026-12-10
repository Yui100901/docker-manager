package diagnostics

import (
	"fmt"
	"strings"

	"github.com/moby/moby/api/types/container"
)

type DriverAvailability struct {
	Driver   string
	Status   string
	Readable bool
	Reason   string
}

func InspectLogDriver(inspect container.InspectResponse) string {
	if inspect.HostConfig == nil {
		return ""
	}
	return strings.TrimSpace(inspect.HostConfig.LogConfig.Type)
}

func LogAvailability(inspect container.InspectResponse) DriverAvailability {
	return DriverReadability(InspectLogDriver(inspect))
}

func DriverReadability(driver string) DriverAvailability {
	driver = strings.ToLower(strings.TrimSpace(driver))
	if driver == "" {
		return DriverAvailability{
			Status:   "unknown",
			Readable: true,
			Reason:   "log driver is unavailable from inspect; docker logs will be attempted",
		}
	}
	switch driver {
	case "json-file", "local", "journald":
		return DriverAvailability{
			Driver:   driver,
			Status:   "supported",
			Readable: true,
			Reason:   fmt.Sprintf("docker logs supports the %s log driver", driver),
		}
	case "none":
		return DriverAvailability{
			Driver:   driver,
			Status:   "disabled",
			Readable: false,
			Reason:   "container logging is disabled by the none log driver",
		}
	case "syslog", "gelf", "fluentd", "awslogs", "splunk", "etwlogs", "gcplogs", "logentries":
		return DriverAvailability{
			Driver:   driver,
			Status:   "unsupported",
			Readable: false,
			Reason:   fmt.Sprintf("docker logs does not read logs from the %s log driver", driver),
		}
	default:
		return DriverAvailability{
			Driver:   driver,
			Status:   "unknown",
			Readable: true,
			Reason:   fmt.Sprintf("log driver %s is not in the built-in support list; docker logs will be attempted", driver),
		}
	}
}
