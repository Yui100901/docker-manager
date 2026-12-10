package diagnostics

import (
	"context"
	"docker-manager/internal/docker"
	"github.com/Yui100901/docker-manager/sdk/prune"
)

const (
	pruneKindContainer  = "container"
	pruneKindImage      = "image"
	pruneKindVolume     = "volume"
	pruneKindBuildCache = "build-cache"
)

func buildPruneScope(o PruneReportOptions) (PruneScope, error) {
	return prune.NewScope(prune.FilterOptions{Only: o.Only, Filters: o.Filters, Until: o.Until, UntilValues: o.UntilValues, ProtectLabels: o.ProtectLabels})
}
func buildPruneReport(u pruneDiskUsage, s PruneScope) PruneReport {
	r, _ := buildPruneReportWithContext(context.Background(), u, s)
	return r
}
func buildPruneReportWithContext(ctx context.Context, u pruneDiskUsage, s PruneScope) (PruneReport, error) {
	return buildPruneReportWithVolumeRefs(ctx, u, s, nil, nil)
}
func refIDs(refs map[string][]VolumeContainerRef) map[string][]string {
	result := make(map[string][]string, len(refs))
	for name, items := range refs {
		for _, item := range items {
			result[name] = append(result[name], item.ID)
		}
	}
	return result
}
func checkedVolumeRefs(ctx context.Context, svc prune.Client) (map[string][]string, []string, error) {
	refs, warnings, err := inspectPruneVolumeRefs(ctx, svc)
	return refIDs(refs), warnings, err
}
func buildPruneReportWithVolumeRefs(ctx context.Context, u pruneDiskUsage, s PruneScope, refs map[string][]VolumeContainerRef, warnings []string) (PruneReport, error) {
	p, err := prune.BuildPlan(ctx, docker.Endpoint(), u, s, refIDs(refs), warnings)
	return reportFromPlan(p), err
}
func reportFromPlan(p prune.Plan) PruneReport {
	return PruneReport{preview: &p, GeneratedAt: p.GeneratedAt, DockerEndpoint: p.DockerEndpoint, StoppedContainers: p.StoppedContainers, DanglingImages: p.DanglingImages, UnusedVolumes: p.UnusedVolumes, BuildCaches: p.BuildCaches, EstimatedBytes: p.EstimatedBytes, Warnings: p.Warnings, Scope: p.Scope}
}
func applyPruneReport(ctx context.Context, svc pruneDockerService, r PruneReport) (PruneApplyResult, error) {
	p := prune.Plan{GeneratedAt: r.GeneratedAt, DockerEndpoint: r.DockerEndpoint, StoppedContainers: r.StoppedContainers, DanglingImages: r.DanglingImages, UnusedVolumes: r.UnusedVolumes, BuildCaches: r.BuildCaches, EstimatedBytes: r.EstimatedBytes, Warnings: r.Warnings, Scope: r.Scope}
	if r.preview != nil {
		p = *r.preview
	}
	return prune.Apply(ctx, svc, p, prune.ApplyOptions{AllowNonAtomic: r.NonAtomicDeleteAcknowledged, VolumeReferences: checkedVolumeRefs})
}
