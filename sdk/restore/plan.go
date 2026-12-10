package restore

import (
	"context"
	"fmt"
	"os"
	"sort"

	"github.com/Yui100901/docker-manager/sdk/bundle"
	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
)

func preview(ctx context.Context, svc Engine, backupDir, source, checksumText, signatureText string, manifest bundle.Manifest, opts Options) (RestorePlanReport, error) {
	if len(manifest.Containers) == 0 {
		return RestorePlanReport{}, fmt.Errorf("manifest does not contain any containers")
	}
	if opts.Name != "" && len(manifest.Containers) != 1 {
		return RestorePlanReport{}, fmt.Errorf("--name 只支持恢复单个备份")
	}
	if err := ValidateManifest(backupDir, manifest, opts); err != nil {
		return RestorePlanReport{}, err
	}
	report := RestorePlanReport{
		Source:         source,
		DockerEndpoint: opts.Endpoint,
		Checksum:       checksumText,
		Signature:      signatureText,
		ContainerCount: len(manifest.Containers),
		Options: RestorePlanOptions{
			Replace:              opts.Replace,
			NoStart:              opts.NoStart,
			Name:                 opts.Name,
			AllowDangerousConfig: opts.AllowUnsafeHostConfig,
		},
	}
	ports, portWarnings := currentRestorePortBindings(ctx, svc)
	for _, entry := range manifest.Containers {
		entryDir, err := bundle.EntryDir(backupDir, entry)
		if err != nil {
			return report, err
		}
		inspect, err := bundle.ReadContainer(entryDir, entry)
		if err != nil {
			return report, err
		}
		name, err := TargetName(entry, inspect, opts)
		if err != nil {
			return report, err
		}
		ports = append(ports, restoreContainerHostPortBindings(inspect, name)...)
	}
	report.Warnings = append(report.Warnings, portWarnings...)
	plans := make([]RestoreContainerPlan, len(manifest.Containers))
	if err := forEachErr(ctx, len(manifest.Containers), backupInspectConcurrency, func(ctx context.Context, i int) error {
		plan, err := buildRestoreContainerPlan(ctx, svc, backupDir, manifest.Containers[i], opts, ports)
		if err != nil {
			return err
		}
		plans[i] = plan
		return nil
	}); err != nil {
		return report, err
	}
	for _, plan := range plans {
		report.Containers = append(report.Containers, plan)
		addRestorePlanSummary(&report.Summary, plan)
	}
	report.Summary.Warnings = len(report.Warnings)
	return report, nil
}

func buildRestoreContainerPlan(ctx context.Context, svc Engine, backupDir string, entry bundle.Container, opts Options, existingPorts []restoreHostPortBinding) (RestoreContainerPlan, error) {
	entryDir := backupDir
	if entry.Path != "" {
		var err error
		entryDir, err = bundle.Path(backupDir, entry.Path)
		if err != nil {
			return RestoreContainerPlan{}, err
		}
	}
	inspect, err := bundle.ReadContainer(entryDir, entry)
	if err != nil {
		return RestoreContainerPlan{}, err
	}
	targetName, err := TargetName(entry, inspect, opts)
	if err != nil {
		return RestoreContainerPlan{}, err
	}
	unsafeConfig, err := EntryRisks(entryDir, entry, inspect)
	if err != nil {
		return RestoreContainerPlan{}, err
	}
	exists, err := svc.ContainerExists(ctx, targetName)
	if err != nil {
		return RestoreContainerPlan{}, err
	}
	plan := RestoreContainerPlan{
		ContainerName: targetName,
		SourceName:    entry.ContainerName,
		EntryDir:      entryDir,
		Ports:         PortBindings(inspect),
		Container:     restoreTargetPlan(exists, opts),
		UnsafeConfig:  unsafeConfig,
	}
	plan.Image = restoreImagePlan(ctx, svc, entryDir, entry, inspect)
	plan.Networks = restoreNetworkPlans(ctx, svc, entryDir, entry.Networks)
	plan.Volumes = restoreVolumePlans(ctx, svc, entryDir, entry.Volumes)
	plan.PortConflicts = restorePortConflicts(inspect, existingPorts, targetName)
	plan.Actions = restoreContainerActions(plan, opts)
	if exists && !opts.Replace {
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("目标容器 %s 已存在；实际恢复需要 --replace 或改用 --name", targetName))
	}
	if len(plan.PortConflicts) > 0 {
		plan.Warnings = append(plan.Warnings, "存在端口冲突，实际恢复前需要释放端口或调整容器配置")
	}
	if len(plan.UnsafeConfig) > 0 {
		if opts.AllowUnsafeHostConfig {
			plan.Warnings = append(plan.Warnings, "检测到高风险恢复配置；已请求显式放行，仍需 --confirm 才会执行")
		} else {
			plan.Warnings = append(plan.Warnings, "检测到高风险恢复配置；默认阻止实际恢复")
		}
	}
	return plan, nil
}

func restoreImagePlan(ctx context.Context, svc Engine, entryDir string, entry bundle.Container, inspect container.InspectResponse) RestoreImagePlan {
	imageRef := entry.Image
	if imageRef == "" && inspect.Config != nil {
		imageRef = inspect.Config.Image
	}
	plan := RestoreImagePlan{ExpectedID: inspect.Image, Ref: imageRef, Archive: entry.ImageArchive, Action: "skip"}
	if entry.ImageArchive != "" {
		imagePath, err := bundle.Path(entryDir, entry.ImageArchive)
		if err != nil {
			plan.Error = err.Error()
			plan.Action = "error"
			return plan
		}
		plan.ArchivePath = imagePath
		plan.Action = "load-archive"
		if _, err := os.Stat(imagePath); err != nil {
			plan.Error = err.Error()
			plan.Action = "error"
			return plan
		}
	}
	if imageRef == "" {
		return plan
	}
	exists, err := svc.ImageExists(ctx, imageRef)
	if err != nil {
		plan.Error = err.Error()
		return plan
	}
	plan.Exists = exists
	if p, ok := unwrapEngine(svc).(imageReader); ok && exists {
		id, err := p.ImageIdentity(ctx, imageRef)
		if err != nil {
			plan.Action = "error"
			plan.Error = err.Error()
			return plan
		}
		plan.CurrentID = id
		if inspect.Image != "" && inspect.Image != id {
			plan.Action = "conflict"
			plan.Error = fmt.Sprintf("%v: tag identifies %s, expected %s", ErrConflict, id, inspect.Image)
			return plan
		}
	}
	if exists && entry.ImageArchive == "" {
		plan.Action = "reuse"
	}
	if exists && entry.ImageArchive != "" {
		plan.Action = "load-archive"
	}
	if !exists && entry.ImageArchive == "" {
		plan.Action = "missing"
	}
	return plan
}

func restoreNetworkPlans(ctx context.Context, svc Engine, entryDir string, refs []bundle.ResourceRef) []RestoreResourcePlan {
	plans := make([]RestoreResourcePlan, len(refs))
	forEach(ctx, len(refs), backupInspectConcurrency, func(ctx context.Context, i int) {
		ref := refs[i]
		plan := RestoreResourcePlan{Name: ref.Name, File: ref.File, Action: "create"}
		expected, err := bundle.ReadNetwork(entryDir, ref)
		if err != nil {
			plan.Action = "error"
			plan.Error = err.Error()
			plans[i] = plan
			return
		}
		actual, err := svc.InspectNetwork(ctx, ref.Name)
		if err != nil {
			if cerrdefs.IsNotFound(err) {
				plans[i] = plan
				return
			}
			plan.Action = "error"
			plan.Error = err.Error()
			plans[i] = plan
			return
		}
		plan.Exists = true
		plan.Action = "reuse"
		plan.Differences = compareRestoreNetwork(expected, actual)
		if len(plan.Differences) > 0 {
			plan.Different = true
			plan.Action = "reuse-different"
		}
		plans[i] = plan
	})
	return plans
}

func restoreVolumePlans(ctx context.Context, svc Engine, entryDir string, refs []bundle.ResourceRef) []RestoreResourcePlan {
	plans := make([]RestoreResourcePlan, len(refs))
	forEach(ctx, len(refs), backupInspectConcurrency, func(ctx context.Context, i int) {
		ref := refs[i]
		plan := RestoreResourcePlan{DataAvailability: "metadata-only", Name: ref.Name, File: ref.File, Action: "create"}
		expected, err := bundle.ReadVolume(entryDir, ref)
		if err != nil {
			plan.Action = "error"
			plan.Error = err.Error()
			plans[i] = plan
			return
		}
		actual, err := svc.InspectVolume(ctx, ref.Name)
		if err != nil {
			if cerrdefs.IsNotFound(err) {
				plans[i] = plan
				return
			}
			plan.Action = "error"
			plan.Error = err.Error()
			plans[i] = plan
			return
		}
		plan.Exists = true
		plan.Action = "reuse"
		plan.Differences = compareRestoreVolume(expected, actual)
		if len(plan.Differences) > 0 {
			plan.Different = true
			plan.Action = "reuse-different"
		}
		plans[i] = plan
	})
	return plans
}

func restoreTargetPlan(exists bool, opts Options) RestoreTargetPlan {
	switch {
	case exists && opts.Replace:
		return RestoreTargetPlan{Exists: true, Action: "replace"}
	case exists:
		return RestoreTargetPlan{Exists: true, Action: "conflict"}
	default:
		return RestoreTargetPlan{Exists: false, Action: "create"}
	}
}

func restoreContainerActions(plan RestoreContainerPlan, opts Options) []string {
	var actions []string
	if plan.Image.Action == "load-archive" {
		actions = append(actions, "load-image")
	}
	for _, net := range plan.Networks {
		if net.Action == "create" {
			actions = append(actions, "create-network:"+net.Name)
		}
	}
	for _, vol := range plan.Volumes {
		if vol.Action == "create" {
			actions = append(actions, "create-volume:"+vol.Name)
		}
	}
	if plan.Container.Action == "replace" {
		actions = append(actions, "stage-existing-container:"+plan.ContainerName)
	}
	actions = append(actions, "create-container:"+plan.ContainerName)
	if !opts.NoStart {
		actions = append(actions, "start-container:"+plan.ContainerName)
	}
	if plan.Container.Action == "replace" {
		actions = append(actions, "remove-staged-container:"+plan.ContainerName)
	}
	return actions
}

func currentRestorePortBindings(ctx context.Context, svc Engine) ([]restoreHostPortBinding, []string) {
	containers, err := svc.ListContainers(ctx, true)
	if err != nil {
		return nil, []string{fmt.Sprintf("无法列出现有容器检查端口冲突: %v", err)}
	}
	type portBindingInspectResult struct {
		bindings []restoreHostPortBinding
		warning  string
	}
	inspectResults := make([]portBindingInspectResult, len(containers))
	forEach(ctx, len(containers), backupInspectConcurrency, func(ctx context.Context, i int) {
		summary := containers[i]
		ref := summary.ID
		if ref == "" {
			ref = firstContainerName(summary.Names)
		}
		if ref == "" {
			return
		}
		inspect, err := svc.InspectContainer(ctx, ref)
		if err != nil {
			inspectResults[i].warning = fmt.Sprintf("无法 inspect 容器 %s 检查端口冲突: %v", ref, err)
			return
		}
		name := normalizeContainerName(inspect.Name)
		if name == "" {
			name = firstContainerName(summary.Names)
		}
		if name == "" {
			name = restoreShortID(summary.ID)
		}
		inspectResults[i] = portBindingInspectResult{bindings: restoreContainerHostPortBindings(inspect, name)}
	})
	var result []restoreHostPortBinding
	var warnings []string
	for _, item := range inspectResults {
		if item.warning != "" {
			warnings = append(warnings, item.warning)
			continue
		}
		result = append(result, item.bindings...)
	}
	return result, warnings
}

func restorePortConflicts(inspect container.InspectResponse, existing []restoreHostPortBinding, target string) []RestorePortConflict {
	var out []RestorePortConflict
	seen := map[RestorePortConflict]bool{}
	for _, want := range restoreContainerHostPortBindings(inspect, target) {
		for _, bound := range existing {
			if target == bound.owner || !restoreHostPortsConflict(want, bound) {
				continue
			}
			c := RestorePortConflict{Port: want.String(), Container: bound.owner}
			if !seen[c] {
				out = append(out, c)
				seen[c] = true
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Port == out[j].Port {
			return out[i].Container < out[j].Container
		}
		return out[i].Port < out[j].Port
	})
	return out
}
