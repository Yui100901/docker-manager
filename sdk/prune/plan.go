package prune

import (
	"context"
	"fmt"
	"time"

	mobyclient "github.com/moby/moby/client"
)

func UsageOptions(scope Scope) mobyclient.DiskUsageOptions {
	if len(scope.Only) == 0 {
		return mobyclient.DiskUsageOptions{}
	}
	return mobyclient.DiskUsageOptions{
		Containers: scope.Includes(pruneKindContainer),
		Images:     scope.Includes(pruneKindImage),
		Volumes:    scope.Includes(pruneKindVolume),
		BuildCache: scope.Includes(pruneKindBuildCache),
	}
}

func BuildPlan(ctx context.Context, endpoint string, usage DiskUsage, scope Scope, volumeRefs map[string][]string, warnings []string) (Plan, error) {
	snapshotTime := time.Now()
	resolvedScope, err := resolvePruneScopeUntil(scope, snapshotTime)
	if err != nil {
		return Plan{}, err
	}
	scope = resolvedScope
	report := Plan{
		GeneratedAt:      snapshotTime.Format(time.RFC3339),
		DockerEndpoint:   endpoint,
		VolumeReferences: volumeRefs,
		Scope:            scope,
		Warnings:         append([]string(nil), warnings...),
	}
	seenContainers := make(map[string]struct{})
	seenImages := make(map[string]struct{})
	seenVolumes := make(map[string]struct{})
	seenBuildCaches := make(map[string]struct{})
	buildCacheCutoff, hasBuildCacheCutoff := scope.untilTime()
	for _, c := range usage.Containers {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		if c == nil || !stopped(string(c.State)) {
			continue
		}
		if !scope.Includes(pruneKindContainer) || !scope.matchesLabels(c.Labels) || !scope.matchesCreatedUnix(c.Created) {
			continue
		}
		if _, duplicate := seenContainers[c.ID]; duplicate {
			continue
		}
		seenContainers[c.ID] = struct{}{}
		report.StoppedContainers = append(report.StoppedContainers, Container{
			ID:     c.ID,
			Name:   firstContainerName(c.Names),
			Image:  c.Image,
			Status: c.Status,
			Size:   c.SizeRw,
		})
		addPositiveSize(&report.EstimatedBytes, c.SizeRw)
	}
	for _, img := range usage.Images {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		if img == nil || !isDanglingImage(img) {
			continue
		}
		if !scope.Includes(pruneKindImage) || !scope.matchesLabels(img.Labels) || !scope.matchesCreatedUnix(img.Created) {
			continue
		}
		imageKey := normalizedPruneImageID(img.ID)
		if _, duplicate := seenImages[imageKey]; duplicate {
			continue
		}
		seenImages[imageKey] = struct{}{}
		report.DanglingImages = append(report.DanglingImages, Image{
			ID:       img.ID,
			RepoTags: cleanRepoTags(img.RepoTags),
			Size:     img.Size,
		})
		addPositiveSize(&report.EstimatedBytes, img.Size)
	}
	for _, vol := range usage.Volumes {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		if vol == nil || vol.UsageData == nil || vol.UsageData.RefCount != 0 {
			continue
		}
		if !scope.Includes(pruneKindVolume) || !scope.matchesLabels(vol.Labels) || !scope.matchesCreatedString(vol.CreatedAt) {
			continue
		}
		if refs := volumeRefs[vol.Name]; len(refs) > 0 {
			report.Warnings = append(report.Warnings, fmt.Sprintf("volume %s 的 DiskUsage refcount=0，但 inspect 发现仍被 %d 个容器引用，已跳过清理候选", vol.Name, len(refs)))
			continue
		}
		if _, duplicate := seenVolumes[vol.Name]; duplicate {
			continue
		}
		seenVolumes[vol.Name] = struct{}{}
		report.UnusedVolumes = append(report.UnusedVolumes, Volume{
			Name:     vol.Name,
			Driver:   vol.Driver,
			Size:     vol.UsageData.Size,
			RefCount: vol.UsageData.RefCount,
			Snapshot: SnapshotVolume(vol),
		})
		addPositiveSize(&report.EstimatedBytes, vol.UsageData.Size)
	}
	for _, cache := range usage.BuildCache {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		if cache == nil || cache.InUse {
			continue
		}
		if !scope.IncludesBuildCache() {
			continue
		}
		if hasBuildCacheCutoff && cache.LastUsedAt != nil && cache.LastUsedAt.After(buildCacheCutoff) {
			continue
		}
		if _, duplicate := seenBuildCaches[cache.ID]; duplicate {
			continue
		}
		seenBuildCaches[cache.ID] = struct{}{}
		report.BuildCaches = append(report.BuildCaches, BuildCache{
			ID:          cache.ID,
			Type:        cache.Type,
			Description: cache.Description,
			Size:        cache.Size,
			Snapshot:    SnapshotCache(cache, buildCacheCutoff, hasBuildCacheCutoff),
		})
		addPositiveSize(&report.EstimatedBytes, cache.Size)
	}
	if err := ctx.Err(); err != nil {
		return report, err
	}
	sortPruneReport(&report)
	return report, nil
}
