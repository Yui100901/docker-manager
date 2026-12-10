package report

import sdk "github.com/Yui100901/docker-manager/sdk/diagnostics/policy"

const MetricScopeHealth = sdk.MetricScopeHealth
const MetricScopeNetwork = sdk.MetricScopeNetwork
const MetricScopeLogs = sdk.MetricScopeLogs
const MetricScopeVolumes = sdk.MetricScopeVolumes
const MetricScopePrune = sdk.MetricScopePrune

type ScopedThreshold = sdk.ScopedThreshold

func MetricDefinitions(scope string) []MetricDefinition { return sdk.MetricDefinitions(scope) }
func ScopedMetricDefinitions() []MetricDefinition       { return sdk.ScopedMetricDefinitions() }
func ParseScopedThresholds(values []string) ([]ScopedThreshold, error) {
	return sdk.ParseScopedThresholds(values)
}
