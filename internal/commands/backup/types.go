package backup

import (
	"context"
	"io"
	"time"

	"docker-manager/internal/docker"

	"github.com/Yui100901/docker-manager/sdk/bundle"
	"github.com/Yui100901/docker-manager/sdk/restore"
	"github.com/moby/moby/api/types/container"
)

const (
	backupManifestName  = "manifest.json"
	backupInspectName   = "container.inspect.json"
	backupComposeName   = "docker-compose.yml"
	backupReadmeName    = "README.md"
	backupRestoreName   = "restore.sh"
	backupChecksumName  = "checksums.txt"
	backupSignatureName = "checksums.txt.sig"
	backupRoot          = "docker-backups"
)

type backupDockerService interface {
	restore.Engine
	SaveImage(context.Context, []string, string) error
}

var newBackupDockerService = func() (backupDockerService, error) {
	cli, err := docker.NewMobyClient()
	if err != nil {
		return nil, err
	}
	return &dockerBackupService{MobyEngine: restore.NewEngine(cli), cli: cli}, nil
}

type BackupOptions struct {
	OutputDir      string
	IncludeImage   bool
	DryRun         bool
	Bundle         bool
	BundleOutput   string
	Encrypt        bool
	PassphraseFile string
	SplitSize      string
	Merge          bool
	SigningKey     string
	Output         io.Writer

	itemBudgetReserved bool
	preparedInspects   map[string]container.InspectResponse
}

type RestoreOptions struct {
	Name                  string
	Replace               bool
	NoStart               bool
	DryRun                bool
	Confirm               bool
	AllowUnsafeHostConfig bool
	Format                string
	PassphraseFile        string
	SkipChecksum          bool
	TrustedPublicKey      string
	ReadyTimeout          time.Duration
	MaxArchiveBytes       int64
	MaxExpandedBytes      int64
	MaxJSONBytes          int64
	MaxParts              int
	Output                io.Writer

	itemBudget *restoreItemBudget
}

type BackupManifest = bundle.Manifest
type BackupContainerManifest = bundle.Container
type BackupResourceRef = bundle.ResourceRef
type BackupMountRef = bundle.MountRef
type BackupDeviceRef = bundle.DeviceRef

type RestorePlanReport = restore.RestorePlanReport
type RestorePlanOptions = restore.RestorePlanOptions
type RestorePlanSummary = restore.RestorePlanSummary
type RestoreContainerPlan = restore.RestoreContainerPlan
type RestoreImagePlan = restore.RestoreImagePlan
type RestoreResourcePlan = restore.RestoreResourcePlan
type RestoreTargetPlan = restore.RestoreTargetPlan
type RestorePortConflict = restore.RestorePortConflict

type BackupContainersResult struct {
	Paths []string
}
