package backup

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Yui100901/docker-manager/sdk/bundle"
	"github.com/Yui100901/docker-manager/sdk/restore"
)

func buildRestorePlanReport(ctx context.Context, backupPath string, opts RestoreOptions) (RestorePlanReport, error) {
	ctx = backupContext(ctx)
	if err := checkBackupContext(ctx); err != nil {
		return RestorePlanReport{}, err
	}
	resolvedDir, cleanup, err := resolveRestoreBackupDirWithOptions(ctx, backupPath, opts)
	if err != nil {
		return RestorePlanReport{}, err
	}
	if cleanup != nil {
		defer cleanup()
	}
	if opts.TrustedPublicKey != "" && opts.SkipChecksum {
		return RestorePlanReport{}, fmt.Errorf("trusted public key verification requires checksum verification")
	}
	signatureText, err := verifyBackupSignatureWithContext(ctx, resolvedDir, opts.TrustedPublicKey)
	if err != nil {
		return RestorePlanReport{}, fmt.Errorf("verify backup signature: %w", err)
	}
	checksumText := checksumStatus(opts.SkipChecksum, filepath.Join(resolvedDir, backupChecksumName))
	if !opts.SkipChecksum {
		if _, err := verifyBackupChecksumsWithContext(ctx, resolvedDir); err != nil {
			return RestorePlanReport{}, fmt.Errorf("verify checksums: %w", err)
		}
	}
	svc, err := newBackupDockerService()
	if err != nil {
		return RestorePlanReport{}, err
	}
	return buildRestorePlanReportFromDir(ctx, svc, resolvedDir, backupPath, checksumText, signatureText, opts)
}

func buildRestorePlanReportFromDir(ctx context.Context, svc backupDockerService, backupDir, source string, checksumText, signatureText string, opts RestoreOptions) (RestorePlanReport, error) {
	limits, err := resolveRestoreLimits(opts)
	if err != nil {
		return RestorePlanReport{}, err
	}
	manifest, err := readBackupManifestWithLimit(backupDir, limits.jsonBytes)
	if err != nil {
		return RestorePlanReport{}, err
	}
	if err := validateRestoreJSONBudgetWithLimit(backupDir, manifest, limits.jsonBytes); err != nil {
		return RestorePlanReport{}, err
	}
	return buildRestorePlanReportFromManifest(ctx, svc, backupDir, source, checksumText, signatureText, manifest, opts, true)
}

func buildRestorePlanReportFromPrepared(ctx context.Context, prepared *preparedRestoreBackup, checksumText string, opts RestoreOptions) (RestorePlanReport, error) {
	if prepared == nil {
		return RestorePlanReport{}, fmt.Errorf("prepared restore backup is required")
	}
	if !prepared.itemBudgetReserved {
		return RestorePlanReport{}, fmt.Errorf("prepared restore item budget has not been reserved")
	}
	return buildRestorePlanReportFromManifest(
		ctx,
		prepared.svc,
		prepared.dir,
		prepared.source,
		checksumText,
		prepared.signatureStatus,
		prepared.manifest,
		opts,
		false,
	)
}

func buildRestorePlanReportFromManifest(ctx context.Context, svc backupDockerService, backupDir, source string, checksumText, signatureText string, manifest BackupManifest, opts RestoreOptions, reserveItemBudget bool) (RestorePlanReport, error) {
	if len(manifest.Containers) == 0 {
		return RestorePlanReport{}, fmt.Errorf("manifest does not contain any containers")
	}
	if opts.Name != "" && len(manifest.Containers) != 1 {
		return RestorePlanReport{}, fmt.Errorf("--name 只支持恢复单个备份")
	}
	if reserveItemBudget {
		if err := reserveRestoreManifestItems(ctx, manifest, opts.itemBudget); err != nil {
			return RestorePlanReport{}, err
		}
	}
	return restore.Preview(ctx, svc, &bundle.Archive{Dir: backupDir, Manifest: manifest, Checksum: checksumText, Signature: signatureText}, opts.sdk(source))
}

func printRestorePlanReport(w io.Writer, report RestorePlanReport) {
	fmt.Fprintf(w, "恢复计划: %s\n", report.Source)
	if report.DockerEndpoint != "" {
		fmt.Fprintf(w, "目标 Docker: %s\n", report.DockerEndpoint)
	}
	fmt.Fprintf(w, "容器数量: %d checksum=%s signature=%s\n", report.ContainerCount, report.Checksum, report.Signature)
	fmt.Fprintf(w, "摘要: 镜像导入=%d 已存在镜像=%d network创建=%d 已存在network=%d 差异network=%d volume创建=%d 已存在volume=%d 差异volume=%d 容器创建=%d 替换=%d 冲突=%d 端口冲突=%d 高风险配置=%d\n\n",
		report.Summary.ImagesToLoad,
		report.Summary.ImagesPresent,
		report.Summary.NetworksToCreate,
		report.Summary.NetworksPresent,
		report.Summary.NetworksDifferent,
		report.Summary.VolumesToCreate,
		report.Summary.VolumesPresent,
		report.Summary.VolumesDifferent,
		report.Summary.ContainersToCreate,
		report.Summary.ContainersToReplace,
		report.Summary.ContainerConflicts,
		report.Summary.PortConflicts,
		report.Summary.UnsafeContainers,
	)
	for _, warning := range report.Warnings {
		fmt.Fprintf(w, "警告: %s\n", warning)
	}
	if len(report.Warnings) > 0 {
		fmt.Fprintln(w)
	}
	for _, plan := range report.Containers {
		printRestoreContainerPlan(w, plan)
	}
}

func printRestoreContainerPlan(w io.Writer, plan RestoreContainerPlan) {
	fmt.Fprintf(w, "- 容器: %s", plan.ContainerName)
	if plan.SourceName != "" && plan.SourceName != plan.ContainerName {
		fmt.Fprintf(w, " source=%s", plan.SourceName)
	}
	fmt.Fprintf(w, " action=%s backup=%s\n", plan.Container.Action, plan.EntryDir)
	if plan.Image.Ref != "" || plan.Image.Archive != "" {
		fmt.Fprintf(w, "  镜像: ref=%s archive=%s exists=%v action=%s\n", plan.Image.Ref, plan.Image.Archive, plan.Image.Exists, plan.Image.Action)
		if plan.Image.Error != "" {
			fmt.Fprintf(w, "    error=%s\n", plan.Image.Error)
		}
	}
	printRestoreResourcePlans(w, "network", plan.Networks)
	printRestoreResourcePlans(w, "volume", plan.Volumes)
	if len(plan.Ports) > 0 {
		fmt.Fprintf(w, "  端口: %s\n", strings.Join(plan.Ports, ", "))
	}
	for _, conflict := range plan.PortConflicts {
		fmt.Fprintf(w, "  端口冲突: %s 已被 %s 使用\n", conflict.Port, conflict.Container)
	}
	if len(plan.Actions) > 0 {
		fmt.Fprintf(w, "  动作: %s\n", strings.Join(plan.Actions, ", "))
	}
	for _, risk := range plan.UnsafeConfig {
		fmt.Fprintf(w, "  高风险恢复配置: %s\n", risk)
	}
	for _, warning := range plan.Warnings {
		fmt.Fprintf(w, "  预检提示: %s\n", warning)
	}
}

func printRestoreResourcePlans(w io.Writer, kind string, plans []RestoreResourcePlan) {
	for _, plan := range plans {
		fmt.Fprintf(w, "  %s: %s exists=%v action=%s", kind, plan.Name, plan.Exists, plan.Action)
		if plan.DataAvailability == "metadata-only" {
			fmt.Fprint(w, " · 仅卷元数据")
		}
		if plan.Error != "" {
			fmt.Fprintf(w, " error=%s", plan.Error)
		}
		fmt.Fprintln(w)
		for _, diff := range plan.Differences {
			fmt.Fprintf(w, "    diff: %s\n", diff)
		}
	}
}

// Reports use the same machine-readable status as bundle.Open.
func checksumStatus(skip bool, checksum string) string {
	if skip {
		return "skipped"
	}
	if _, err := os.Stat(checksum); err == nil {
		return "verified"
	}
	return "missing"
}
