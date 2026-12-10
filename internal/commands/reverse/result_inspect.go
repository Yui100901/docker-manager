package reverse

import (
	"context"
	"log"
	"sort"

	"docker-manager/internal/parallel"
	"docker-manager/internal/runcontrol"

	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/api/types/volume"
)

type reverseInspectResult struct {
	parsed ParsedResult
	err    error
	ok     bool
}

func inspectReverseVolumeMetadata(ctx context.Context, names []string) (map[string]volume.Volume, error) {
	meta := map[string]volume.Volume{}
	if len(names) == 0 {
		return meta, nil
	}
	if err := runcontrol.CheckItems(ctx, "volume", len(names)); err != nil {
		return nil, err
	}
	results := make([]volume.Volume, len(names))
	errs := make([]error, len(names))
	ok := make([]bool, len(names))
	parallel.ForEachIndex(ctx, len(names), reverseInspectConcurrency, func(ctx context.Context, i int) {
		result, err := containerManager.InspectVolumeContext(ctx, names[i])
		if err != nil {
			errs[i] = err
			return
		}
		results[i] = result
		ok[i] = true
	})
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for i, name := range names {
		if errs[i] != nil {
			log.Printf("volume %s inspect failed: %v", name, errs[i])
			continue
		}
		if ok[i] {
			meta[name] = results[i]
		}
	}
	return meta, nil
}

func inspectReverseNetworkMetadata(ctx context.Context, names []string) (map[string]network.Inspect, error) {
	meta := map[string]network.Inspect{}
	if len(names) == 0 {
		return meta, nil
	}
	if err := runcontrol.CheckItems(ctx, "network", len(names)); err != nil {
		return nil, err
	}
	results := make([]network.Inspect, len(names))
	errs := make([]error, len(names))
	ok := make([]bool, len(names))
	parallel.ForEachIndex(ctx, len(names), reverseInspectConcurrency, func(ctx context.Context, i int) {
		result, err := containerManager.InspectNetworkContext(ctx, names[i])
		if err != nil {
			errs[i] = err
			return
		}
		results[i] = result
		ok[i] = true
	})
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for i, name := range names {
		if errs[i] != nil {
			log.Printf("network %s inspect failed: %v", name, errs[i])
			continue
		}
		if ok[i] {
			meta[name] = results[i]
		}
	}
	return meta, nil
}

func sortedBoolMapKeys(src map[string]bool) []string {
	keys := make([]string, 0, len(src))
	for key := range src {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
