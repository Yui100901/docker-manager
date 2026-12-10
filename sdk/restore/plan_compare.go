package restore

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/api/types/volume"
)

func compareRestoreNetwork(expected, actual network.Inspect) []string {
	w, g := effectiveNetworkDefinition(newRestoreNetworkFingerprint(expected)), effectiveNetworkDefinition(newRestoreNetworkFingerprint(actual))
	var diffs []string
	add := func(key string, want, got any) {
		if !reflect.DeepEqual(want, got) {
			diffs = append(diffs, key+" differs")
		}
	}
	add("name", w.Name, g.Name)
	add("driver", w.Driver, g.Driver)
	add("scope", w.Scope, g.Scope)
	add("internal", w.Internal, g.Internal)
	add("attachable", w.Attachable, g.Attachable)
	add("ingress", w.Ingress, g.Ingress)
	add("config_only", w.ConfigOnly, g.ConfigOnly)
	add("config_from", w.ConfigFrom, g.ConfigFrom)
	add("enable_ipv4", w.EnableIPv4, g.EnableIPv4)
	add("enable_ipv6", w.EnableIPv6, g.EnableIPv6)
	add("ipam.driver", w.IPAM.Driver, g.IPAM.Driver)
	add("ipam.options", w.IPAM.Options, g.IPAM.Options)
	add("ipam.config", w.IPAM.Config, g.IPAM.Config)
	add("options", w.Options, g.Options)
	add("labels", w.Labels, g.Labels)
	return diffs
}

func compareRestoreVolume(expected, actual volume.Volume) []string {
	var diffs []string
	if expected.Driver != actual.Driver {
		diffs = append(diffs, fmt.Sprintf("driver: backup=%s current=%s", expected.Driver, actual.Driver))
	}
	if !reflect.DeepEqual(expected.Options, actual.Options) {
		diffs = append(diffs, "options differ")
	}
	if !reflect.DeepEqual(expected.Labels, actual.Labels) {
		diffs = append(diffs, "labels differ")
	}
	return diffs
}

func jsonEqual(a, b interface{}) bool {
	left, leftErr := json.Marshal(a)
	right, rightErr := json.Marshal(b)
	return leftErr == nil && rightErr == nil && string(left) == string(right)
}

func restoreShortID(id string) string {
	id = strings.TrimPrefix(id, "sha256:")
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

func addRestorePlanSummary(summary *RestorePlanSummary, plan RestoreContainerPlan) {
	switch plan.Image.Action {
	case "load-archive":
		summary.ImagesToLoad++
	case "reuse":
		summary.ImagesPresent++
	}
	for _, net := range plan.Networks {
		if net.Exists {
			summary.NetworksPresent++
		} else {
			summary.NetworksToCreate++
		}
		if net.Different {
			summary.NetworksDifferent++
		}
	}
	for _, vol := range plan.Volumes {
		if vol.Exists {
			summary.VolumesPresent++
		} else {
			summary.VolumesToCreate++
		}
		if vol.Different {
			summary.VolumesDifferent++
		}
	}
	switch plan.Container.Action {
	case "replace":
		summary.ContainersToReplace++
	case "conflict":
		summary.ContainerConflicts++
	default:
		summary.ContainersToCreate++
	}
	summary.PortConflicts += len(plan.PortConflicts)
	if len(plan.UnsafeConfig) > 0 {
		summary.UnsafeContainers++
	}
}
