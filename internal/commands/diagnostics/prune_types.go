package diagnostics

import (
	"docker-manager/internal/commandflags"
	rpt "docker-manager/internal/report"
	"github.com/Yui100901/docker-manager/sdk/prune"
)

type PruneReportOptions struct {
	Apply                bool
	Confirm              bool
	AllowNonAtomicDelete bool
	Only                 []string
	Filters              []string
	Until                string
	UntilValues          []string
	ProtectLabels        []string
	commandflags.FormatOptions
	commandflags.AutomationOptions
}

type PruneReport struct {
	preview                     *prune.Plan
	GeneratedAt                 string               `json:"generated_at"`
	DockerEndpoint              string               `json:"docker_endpoint"`
	StoppedContainers           []PruneContainerRef  `json:"stopped_containers,omitempty"`
	DanglingImages              []PruneImageRef      `json:"dangling_images,omitempty"`
	UnusedVolumes               []PruneVolumeRef     `json:"unused_volumes,omitempty"`
	BuildCaches                 []PruneBuildCacheRef `json:"build_caches,omitempty"`
	EstimatedBytes              uint64               `json:"estimated_bytes"`
	Warnings                    []string             `json:"warnings,omitempty"`
	Applied                     bool                 `json:"applied"`
	Scope                       PruneScope           `json:"scope"`
	ApplyResult                 *PruneApplyResult    `json:"apply_result,omitempty"`
	NonAtomicDeleteAcknowledged bool                 `json:"non_atomic_delete_acknowledged,omitempty"`
	Evaluation                  *rpt.Evaluation      `json:"evaluation,omitempty"`
}

type PruneScope = prune.Scope
type pruneDiskUsage = prune.DiskUsage
type PruneContainerRef = prune.Container
type PruneImageRef = prune.Image
type PruneVolumeRef = prune.Volume
type PruneBuildCacheRef = prune.BuildCache
type PruneApplyResult = prune.Result
type PruneApplyFailure = prune.Failure
type PruneApplyUnknownOutcome = prune.UnknownOutcome
