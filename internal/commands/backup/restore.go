package backup

import (
	"context"
	"fmt"
	"io"
	"log"
	"path/filepath"
	"strings"

	"github.com/Yui100901/docker-manager/sdk/bundle"
	"github.com/Yui100901/docker-manager/sdk/restore"
)

func restoreBackup(ctx context.Context, backupDir string, opts RestoreOptions) error {
	ctx = backupContext(ctx)
	if err := checkBackupContext(ctx); err != nil {
		return err
	}
	if !opts.DryRun && !opts.Confirm {
		return fmt.Errorf("实际恢复需要显式 --confirm；未确认时请使用 dry-run 计划")
	}
	if opts.TrustedPublicKey != "" && opts.SkipChecksum {
		return fmt.Errorf("trusted public key verification requires checksum verification")
	}
	if opts.Output == nil {
		opts.Output = io.Discard
	}
	prepared, err := prepareRestoreBackup(ctx, backupDir, opts)
	if err != nil {
		return err
	}
	defer prepared.Close()
	if !opts.DryRun {
		if err := validatePreparedRestoreSet(ctx, []*preparedRestoreBackup{prepared}, opts); err != nil {
			return err
		}
	}
	return executePreparedRestore(ctx, prepared, opts)
}

func restoreBackupDir(ctx context.Context, backupDir string, opts RestoreOptions) error {
	if err := checkBackupContext(ctx); err != nil {
		return err
	}
	if !opts.DryRun && !opts.Confirm {
		return fmt.Errorf("actual restore requires explicit confirmation")
	}
	if opts.Output == nil {
		opts.Output = io.Discard
	}
	limits, err := resolveRestoreLimits(opts)
	if err != nil {
		return err
	}
	manifest, err := readBackupManifestWithLimit(backupDir, limits.jsonBytes)
	if err != nil {
		return err
	}
	if err := validateRestoreJSONBudgetWithLimit(backupDir, manifest, limits.jsonBytes); err != nil {
		return err
	}
	if len(manifest.Containers) == 0 {
		return fmt.Errorf("manifest does not contain any containers")
	}
	if opts.Name != "" && len(manifest.Containers) != 1 {
		return fmt.Errorf("--name 只支持恢复单个备份")
	}
	if err := reserveRestoreManifestItems(ctx, manifest, opts.itemBudget); err != nil {
		return err
	}
	if err := validateRestoreManifestArtifacts(backupDir, manifest, opts); err != nil {
		return err
	}
	svc, err := newBackupDockerService()
	if err != nil {
		return err
	}
	prepared := &preparedRestoreBackup{source: backupDir, dir: backupDir, manifest: manifest, svc: svc, itemBudgetReserved: true}
	if !opts.DryRun {
		prepared.daemonID, err = svc.DaemonID(ctx)
		if err != nil {
			return err
		}
		prepared.targets, prepared.existingTargets, err = preflightRestoreDockerTargets(ctx, svc, backupDir, manifest, opts)
		if err != nil {
			return err
		}
		if err := validatePreparedRestoreSet(ctx, []*preparedRestoreBackup{prepared}, opts); err != nil {
			return err
		}
	}
	return executePreparedRestore(ctx, prepared, opts)
}

func executePreparedRestore(ctx context.Context, prepared *preparedRestoreBackup, opts RestoreOptions) error {
	if err := checkBackupContext(ctx); err != nil {
		return err
	}
	if !prepared.itemBudgetReserved {
		if err := reserveRestoreManifestItems(ctx, prepared.manifest, opts.itemBudget); err != nil {
			return err
		}
		prepared.itemBudgetReserved = true
	}
	if !opts.DryRun {
		_, err := applyPrepared(ctx, prepared, opts)
		return err
	}
	checksum := checksumPlanText(opts.SkipChecksum, filepath.Join(prepared.dir, backupChecksumName))
	report, err := buildRestorePlanReportFromPrepared(ctx, prepared, checksumStatus(opts.SkipChecksum, filepath.Join(prepared.dir, backupChecksumName)), opts)
	if err != nil {
		return err
	}
	if report.Signature != "" {
		fmt.Fprintf(opts.Output, "恢复来源验证: %s\n", report.Signature)
	}
	fmt.Fprintf(opts.Output, "恢复 dry-run 计划: %s\n  容器数量: %d\n  checksum: %s\n", report.Source, report.ContainerCount, checksum)
	for _, p := range report.Containers {
		printRestoreDryRunContainerPlan(opts.Output, p, opts)
	}
	for _, warning := range report.Warnings {
		fmt.Fprintln(opts.Output, warning)
	}
	log.Printf("Restore summary: containers=%d source=%s", report.ContainerCount, report.Source)
	return nil
}

func printRestoreDryRunContainerPlan(w io.Writer, plan RestoreContainerPlan, opts RestoreOptions) {
	fmt.Fprintf(w, "  - 容器: %s", plan.ContainerName)
	if plan.SourceName != "" && plan.SourceName != plan.ContainerName {
		fmt.Fprintf(w, " source=%s", plan.SourceName)
	}
	fmt.Fprintf(w, " backup=%s\n", plan.EntryDir)
	if plan.Image.Ref != "" {
		fmt.Fprintf(w, "    镜像: %s\n", plan.Image.Ref)
	}
	if plan.Image.Archive != "" {
		fmt.Fprintf(w, "    将导入镜像归档: %s\n", plan.Image.Archive)
	}
	if len(plan.Networks) > 0 {
		fmt.Fprintf(w, "    将创建/复用 network: %s\n", restoreResourceNames(plan.Networks))
	}
	if len(plan.Volumes) > 0 {
		fmt.Fprintf(w, "    将创建/复用 volume: %s（仅卷元数据）\n", restoreResourceNames(plan.Volumes))
	}
	if len(plan.Ports) > 0 {
		fmt.Fprintf(w, "    端口绑定: %s\n", strings.Join(plan.Ports, ", "))
	}
	switch {
	case plan.Container.Exists && opts.Replace:
		fmt.Fprintln(w, "    目标状态: 已存在，将临时改名保留；新容器创建并启动成功后才删除旧容器")
	case plan.Container.Exists:
		fmt.Fprintln(w, "    目标状态: 已存在，存在覆盖冲突")
	default:
		fmt.Fprintln(w, "    目标状态: 不存在，将创建")
	}
	if len(plan.UnsafeConfig) > 0 {
		fmt.Fprintln(w, "    高风险恢复配置（默认阻止实际恢复）:")
		for _, risk := range plan.UnsafeConfig {
			fmt.Fprintf(w, "      - %s\n", risk)
		}
	}
	if opts.NoStart {
		fmt.Fprintln(w, "    启动策略: 只创建，不启动")
	} else {
		fmt.Fprintln(w, "    启动策略: 创建后启动")
	}
	if len(plan.Warnings) > 0 {
		fmt.Fprintln(w, "    预检提示:")
		for _, conflict := range plan.Warnings {
			fmt.Fprintf(w, "      - %s\n", conflict)
		}
	}
}

func restoreResourceNames(resources []RestoreResourcePlan) string {
	names := make([]string, 0, len(resources))
	for _, r := range resources {
		names = append(names, r.Name)
	}
	return strings.Join(names, ", ")
}

func applyPrepared(ctx context.Context, prepared *preparedRestoreBackup, opts RestoreOptions) (restore.Receipt, error) {
	if !prepared.itemBudgetReserved {
		return restore.Receipt{}, fmt.Errorf("restore item budget has not been reserved")
	}
	a := &bundle.Archive{Dir: prepared.dir, Manifest: prepared.manifest, Signature: prepared.signatureStatus}
	r, err := restore.ApplyReviewed(ctx, prepared.svc, prepared.daemonID, a, prepared.existingTargets, opts.sdk(prepared.source))
	if err == nil {
		log.Printf("Restore summary: containers=%d source=%s", len(prepared.manifest.Containers), prepared.source)
	}
	return r, err
}
