package runconfig

import (
	"github.com/moby/moby/api/types/container"
	"maps"
	"slices"
	"strings"
)

func namedVolumeNames(info container.InspectResponse) []string {
	seen := map[string]bool{}
	for _, mount := range info.Mounts {
		if string(mount.Type) == "volume" && mount.Name != "" {
			seen[mount.Name] = true
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

func networkNames(info container.InspectResponse) []string {
	seen := map[string]bool{}
	if info.NetworkSettings != nil {
		for name := range info.NetworkSettings.Networks {
			if isCustomNetwork(name) {
				seen[name] = true
			}
		}
	}
	if info.HostConfig != nil {
		networkMode := string(info.HostConfig.NetworkMode)
		if isCustomNetwork(networkMode) {
			seen[networkMode] = true
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

func isCustomNetwork(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" {
		return false
	}
	switch name {
	case "default", "bridge", "host", "none":
		return false
	default:
		return !strings.HasPrefix(name, "container:") && !strings.HasPrefix(name, "service:")
	}
}
