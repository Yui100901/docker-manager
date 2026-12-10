package backup

import (
	"context"
	"fmt"
	"log"

	"github.com/Yui100901/docker-manager/sdk/bundle"
	"github.com/Yui100901/docker-manager/sdk/restore"
)

type preparedRestoreBackup struct {
	daemonID           string
	source             string
	dir                string
	cleanup            func()
	signatureStatus    string
	manifest           BackupManifest
	svc                backupDockerService
	targets            []string
	existingTargets    map[string]string
	itemBudgetReserved bool
}

func (prepared *preparedRestoreBackup) Close() {
	if prepared != nil && prepared.cleanup != nil {
		prepared.cleanup()
		prepared.cleanup = nil
	}
}

func prepareRestoreBackup(ctx context.Context, source string, opts RestoreOptions) (prepared *preparedRestoreBackup, resultErr error) {
	limits, err := resolveRestoreLimits(opts)
	if err != nil {
		return nil, err
	}
	resolvedDir, cleanup, err := resolveRestoreBackupDirWithOptions(ctx, source, opts)
	if err != nil {
		return nil, err
	}
	prepared = &preparedRestoreBackup{source: source, dir: resolvedDir, cleanup: cleanup}
	defer func(owned *preparedRestoreBackup) {
		if resultErr != nil {
			owned.Close()
		}
	}(prepared)
	prepared.signatureStatus, err = verifyBackupSignatureWithContext(ctx, resolvedDir, opts.TrustedPublicKey)
	if err != nil {
		return nil, fmt.Errorf("verify backup signature: %w", err)
	}
	if !opts.SkipChecksum {
		verified, err := verifyBackupChecksumsWithContext(ctx, resolvedDir)
		if err != nil {
			return nil, fmt.Errorf("verify checksums: %w", err)
		}
		if !verified && !opts.DryRun {
			return nil, fmt.Errorf("checksums.txt is required for confirmed restore; use --skip-checksum only after independently verifying the source")
		}
		if verified {
			log.Printf("Checksum verification passed: %s", resolvedDir)
		}
	} else {
		log.Printf("Skip checksum verification: %s", resolvedDir)
	}
	prepared.manifest, err = readBackupManifestWithLimit(resolvedDir, limits.jsonBytes)
	if err != nil {
		return nil, err
	}
	if err := validateRestoreJSONBudgetWithLimit(resolvedDir, prepared.manifest, limits.jsonBytes); err != nil {
		return nil, err
	}
	if len(prepared.manifest.Containers) == 0 {
		return nil, fmt.Errorf("manifest does not contain any containers")
	}
	if opts.Name != "" && len(prepared.manifest.Containers) != 1 {
		return nil, fmt.Errorf("--name 只支持恢复单个备份")
	}
	if err := reserveRestoreManifestItems(ctx, prepared.manifest, opts.itemBudget); err != nil {
		return nil, err
	}
	prepared.itemBudgetReserved = true
	if err := validateRestoreManifestArtifacts(resolvedDir, prepared.manifest, opts); err != nil {
		return nil, err
	}
	prepared.svc, err = newBackupDockerService()
	if err != nil {
		return nil, err
	}
	if !opts.DryRun {
		prepared.daemonID, err = prepared.svc.DaemonID(ctx)
		if err != nil {
			return nil, err
		}
		prepared.targets, prepared.existingTargets, err = preflightRestoreDockerTargets(ctx, prepared.svc, resolvedDir, prepared.manifest, opts)
		if err != nil {
			return nil, err
		}
	}
	return prepared, nil
}

func validateRestoreManifestArtifacts(dir string, m BackupManifest, o RestoreOptions) error {
	return restore.ValidateManifest(dir, m, o.sdk(dir))
}
func preflightRestoreDockerTargets(ctx context.Context, svc backupDockerService, dir string, m BackupManifest, o RestoreOptions) ([]string, map[string]string, error) {
	return restore.InspectTargets(ctx, svc, dir, m, o.sdk(dir))
}
func validatePreparedRestoreSet(ctx context.Context, items []*preparedRestoreBackup, o RestoreOptions) error {
	if len(items) == 0 {
		return nil
	}
	archives := make([]*bundle.Archive, 0, len(items))
	for _, p := range items {
		archives = append(archives, &bundle.Archive{Dir: p.dir, Manifest: p.manifest})
	}
	return restore.ValidateSet(ctx, items[0].svc, archives, o.sdk(""))
}

var restoreEntryDir = bundle.EntryDir
