package report

import (
	"fmt"
	sdk "github.com/Yui100901/docker-manager/sdk/diagnostics/policy"
	"io"
	"strings"
)

type Level = sdk.Level
type ResourceRef = sdk.ResourceRef
type Finding = sdk.Finding
type FindingCounts = sdk.FindingCounts
type Threshold = sdk.Threshold
type Evaluation = sdk.Evaluation
type MetricDefinition = sdk.MetricDefinition
type Policy = sdk.Policy
type EvaluationInput = sdk.EvaluationInput
type GateError = sdk.GateError

const LevelNone = sdk.LevelNone
const LevelNote = sdk.LevelNote
const LevelWarning = sdk.LevelWarning
const LevelError = sdk.LevelError

func ParsePolicy(failOn string, values []string, definitions []MetricDefinition) (Policy, error) {
	return sdk.ParsePolicy(failOn, values, definitions)
}
func NormalizeLevel(value string) (Level, error) { return sdk.NormalizeLevel(value) }
func levelRank(level Level) int                  { return sdk.LevelRank(level) }
func PrintEvaluationText(w io.Writer, evaluation *Evaluation) {
	if evaluation == nil {
		return
	}
	fmt.Fprintf(w, "\n自动化门禁: %s fail-on=%s note=%d warning=%d error=%d\n",
		strings.ToUpper(evaluation.Status),
		evaluation.FailOn,
		evaluation.Counts.Note,
		evaluation.Counts.Warning,
		evaluation.Counts.Error,
	)
	for _, threshold := range evaluation.Thresholds {
		fmt.Fprintf(w, "  threshold %s: actual=%d maximum=%d breached=%v\n", threshold.Metric, threshold.Actual, threshold.Maximum, threshold.Breached)
	}
}
