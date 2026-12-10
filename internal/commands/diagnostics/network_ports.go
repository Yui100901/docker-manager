package diagnostics

import (
	shared "github.com/Yui100901/docker-manager/sdk/diagnostics"
	"github.com/moby/moby/api/types/container"
)

func networkPortMappings(summary container.Summary, inspect container.InspectResponse, hasInspect bool, containerName string) []PortMappingRef {
	return shared.PortMappings(summary, inspect, hasInspect, containerName)
}
func addNetworkPortMapping(report *NetworkReport, mapping PortMappingRef) {
	p := shared.PortReport{Ports: report.Ports, Risks: report.Risks}
	p.Add(mapping)
	report.Ports, report.Risks = p.Ports, p.Risks
}
func addPortConflictRisks(report *NetworkReport) {
	p := shared.PortReport{Ports: report.Ports, Risks: report.Risks}
	p.CheckConflicts()
	report.Ports, report.Risks = p.Ports, p.Risks
}
