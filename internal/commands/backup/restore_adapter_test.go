package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/Yui100901/docker-manager/sdk/restore"
	"github.com/moby/moby/api/types/container"
)

type stagedRestoreReplacement = restore.Staged

const restoreCandidateOwnerLabel = restore.OwnerLabel

var stageRestoreReplacement = restore.StageReplacement
var rollbackRestoredContainer = restore.RollbackCandidate
var unsafeRestoreHostConfig = restore.UnsafeHostConfig
var copyDockerLoadStream = restore.CopyLoadStream

func createRestoredContainer(ctx context.Context, svc backupDockerService, inspect container.InspectResponse, targetName string, exists bool, expectedExistingID string, opts RestoreOptions) (string, error) {
	return restore.CreateCandidate(ctx, svc, inspect, targetName, exists, expectedExistingID, opts.sdk(""))
}

func (*fakeBackupDockerService) DaemonID(context.Context) (string, error) {
	return "fixture-engine", nil
}

func TestConfirmedRestoreJSONContainsRecheckableReceipt(t *testing.T) {
	dir := writeRestoreFixture(t, basicRestoreInspect("demo"))
	fake := &fakeBackupDockerService{}
	defer replaceBackupServiceFactory(fake)()
	cmd := NewRestoreCommand()
	var out, stderr bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{dir, "--confirm", "--no-start", "--skip-checksum", "--format", "json"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var r restore.Receipt
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatalf("%v: %s", err, out.String())
	}
	if r.DaemonID != "fixture-engine" || r.Outcome != restore.Committed || len(r.Items) < 2 {
		t.Fatalf("%+v", r)
	}
	final := r.Items[len(r.Items)-1]
	if final.Outcome != restore.Committed || final.CandidateID != "restored-id" || final.Owner == "" || final.Name != "demo" {
		t.Fatalf("%+v", final)
	}
}
