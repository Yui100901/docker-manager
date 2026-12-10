package diagnostics

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"docker-manager/internal/docker"
	"docker-manager/internal/report"
	shared "github.com/Yui100901/docker-manager/sdk/diagnostics"
	"github.com/Yui100901/docker-manager/sdk/engine"
)

// The CI fixture uses one published port, a mounted volume and exactly one
// matching log line in the same named container on two isolated Engines.
func TestLiveSDKEndpointsAndCLI(t *testing.T) {
	a, b := os.Getenv("DM_SDK_ENDPOINT_A"), os.Getenv("DM_SDK_ENDPOINT_B")
	if a == "" && b == "" {
		t.Skip("requires two isolated Docker daemons")
	}
	if a == "" || b == "" || a == b {
		t.Fatal("two distinct daemon endpoints are required")
	}
	ids := []string{os.Getenv("DM_SDK_ENDPOINT_A_ID"), os.Getenv("DM_SDK_ENDPOINT_B_ID")}
	if ids[0] == "" || ids[1] == "" || ids[0] == ids[1] {
		t.Fatal("fixture requires independently-created same-name containers")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for i, host := range []string{a, b} {
		wg.Go(func() {
			cli, err := engine.New(engine.Options{Host: host})
			if err != nil {
				t.Error(err)
				return
			}
			defer cli.Close()
			snap := engine.Inventory(ctx, cli)
			if snap.Images.Failure != "" || snap.Containers.Failure != "" || snap.Networks.Failure != "" || snap.Volumes.Failure != "" || len(snap.Images.Items) == 0 || len(snap.Networks.Items) == 0 || len(snap.Volumes.Items) == 0 {
				t.Errorf("incomplete inventory endpoint %d", i)
			}
			found := false
			for _, c := range snap.Containers.Items {
				for _, name := range c.Names {
					if name == "/sdk-target" {
						found = true
						if c.ID != ids[i] {
							t.Errorf("endpoint %d observed wrong fixture %s", i, c.ID)
						}
					}
				}
			}
			if !found {
				t.Errorf("endpoint %d did not contain sdk-target", i)
			}
		})
	}
	wg.Wait()
	if t.Failed() {
		return
	}
	// Endpoint B is dedicated to this fixture. Compare the public SDK with
	// existing CLI implementations against the exact same resource snapshots.
	cli, err := engine.New(engine.Options{Host: b})
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	sdk, err := shared.Collect(ctx, cli, shared.Options{Location: "B", LogKeywords: []string{"fixture-warning"}, FailOn: "warning"})
	if err != nil || sdk.Status != "ok" {
		t.Fatalf("collection %s: %v, %+v", sdk.Status, err, sdk.Checks)
	}
	encoded, err := json.Marshal(sdk)
	if err != nil || strings.Contains(string(encoded), "fixture-secret-never-emit") {
		t.Fatal("report contained raw secret")
	}
	docker.Configure(docker.Options{Host: b, HostSet: true})
	defer docker.Configure(docker.Options{})
	healthOpts := defaultHealthOptions()
	healthOpts.NoLogs = true
	health, err := runHealthReport(ctx, healthOpts)
	if err != nil {
		t.Fatal(err)
	}
	logsOpts := defaultLogsScanOptions()
	logsOpts.Keywords = []string{"fixture-warning"}
	logs, err := runLogsScan(ctx, logsOpts)
	if err != nil {
		t.Fatal(err)
	}
	network, err := runNetworkReport(ctx, NetworkOptions{})
	if err != nil {
		t.Fatal(err)
	}
	volOpts := defaultVolumeOptions()
	volOpts.All = true
	volumes, err := runVolumeReport(ctx, volOpts)
	if err != nil {
		t.Fatal(err)
	}
	netData := networkAutomationData(network)
	if sdk.Evaluation.Metrics["unhealthy"] != uint64(health.Summary.Unhealthy) || health.Summary.Unhealthy != 1 ||
		sdk.Evaluation.Metrics["log_matches"] != uint64(logs.Summary.TotalMatches) || logs.Summary.TotalMatches != 1 ||
		sdk.Evaluation.Metrics["public_bindings"] != netData.metrics["public_bindings"] || netData.metrics["public_bindings"] < 1 {
		t.Fatalf("inconsistent health/log/port results sdk=%v cli=(%d,%d,%d)", sdk.Evaluation.Metrics, health.Summary.Unhealthy, logs.Summary.TotalMatches, netData.metrics["public_bindings"])
	}
	if len(volumes.Volumes) != 1 || len(sdk.Volumes) != 1 || volumes.Volumes[0].Name != "sdk-evidence" || sdk.Volumes[0].Status != "used" || sdk.Volumes[0].Status != volumes.Volumes[0].Status {
		t.Fatalf("volumes SDK %+v CLI %+v", sdk.Volumes, volumes.Volumes)
	}
	var findings []report.Finding
	for _, data := range []automationData{healthAutomationData(health), logsAutomationData(logs), netData, volumeAutomationData(volumes)} {
		findings = append(findings, data.findings...)
	}
	policy, err := report.ParsePolicy("warning", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	gate := policy.Evaluate(report.EvaluationInput{Findings: findings})
	if gate.Status != sdk.Evaluation.Status || sdk.Evaluation.GateError() == nil {
		t.Fatalf("gate CLI=%s SDK=%s", gate.Status, sdk.Evaluation.Status)
	}
	reader := engine.Reader{Client: cli}
	assertOnlyFixture := func() {
		t.Helper()
		rows, err := reader.ListContainers(ctx, true)
		if err != nil || len(rows) != 1 || rows[0].ID != ids[1] {
			t.Fatalf("unexpected containers after diagnostics: %+v (%v)", rows, err)
		}
	}
	assertOnlyFixture()
	size, err := reader.MeasureVolumeSize(ctx, "sdk-evidence", "busybox:1.36.1")
	if err != nil || size <= 0 {
		t.Fatalf("explicit volume measurement size=%d err=%v", size, err)
	}
	assertOnlyFixture()
}
