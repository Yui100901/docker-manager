package diagnostics

import "fmt"

type HealthIssue struct {
	Severity  string `json:"severity"`
	Container string `json:"container,omitempty"`
	Type      string `json:"type"`
	Message   string `json:"message"`
}

func StateIssues(name, state, health string, restarts, threshold, streak, exitCode int, oom bool) []HealthIssue {
	var issues []HealthIssue
	if restarts >= threshold && threshold > 0 {

		issues = append(issues, HealthIssue{
			Severity:  "warn",
			Container: name,
			Type:      "restart-count",
			Message:   fmt.Sprintf("restart count is %d", restarts),
		})
	}
	if health == "unhealthy" {

		issues = append(issues, HealthIssue{
			Severity:  "error",
			Container: name,
			Type:      "unhealthy",
			Message:   fmt.Sprintf("healthcheck unhealthy, failing streak=%d", streak),
		})
	} else if health == "starting" {
		issues = append(issues, HealthIssue{
			Severity:  "warn",
			Container: name,
			Type:      "health-starting",
			Message:   "healthcheck is still starting",
		})
	}
	if state == "restarting" || state == "dead" {
		issues = append(issues, HealthIssue{
			Severity:  "error",
			Container: name,
			Type:      "bad-state",
			Message:   fmt.Sprintf("container state is %s", state),
		})
	}
	if oom {
		issues = append(issues, HealthIssue{
			Severity:  "error",
			Container: name,
			Type:      "oom-killed",
			Message:   "container was OOM killed",
		})
	}
	if state != "running" && exitCode != 0 {
		issues = append(issues, HealthIssue{
			Severity:  "warn",
			Container: name,
			Type:      "non-zero-exit",
			Message:   fmt.Sprintf("container exited with code %d", exitCode),
		})
	}
	return issues
}
