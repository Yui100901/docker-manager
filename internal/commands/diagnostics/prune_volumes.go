package diagnostics

import (
	"context"
	"fmt"

	"docker-manager/internal/runcontrol"
)

func inspectPruneVolumeRefs(ctx context.Context, svc pruneDockerService) (map[string][]VolumeContainerRef, []string, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	containers, err := svc.ListContainers(ctx, true)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, nil, ctxErr
		}
		return nil, []string{fmt.Sprintf("无法列出容器复核 volume 引用，已仅使用 Docker DiskUsage: %v", err)}, nil
	}
	if err := runcontrol.CheckItems(ctx, "container", len(containers)); err != nil {
		return nil, nil, err
	}
	return inspectVolumeContainerRefs(ctx, svc, containers)
}
