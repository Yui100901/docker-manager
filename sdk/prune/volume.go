package prune

import (
	"github.com/moby/moby/api/types/volume"
	"maps"
)

type VolumeIdentity struct {
	Name       string
	CreatedAt  string
	Driver     string
	Mountpoint string
	Scope      string
	Labels     map[string]string
	Options    map[string]string
}

func SnapshotVolume(vol *volume.Volume) *VolumeIdentity {
	if vol == nil {
		return nil
	}
	return &VolumeIdentity{
		Name:       vol.Name,
		CreatedAt:  vol.CreatedAt,
		Driver:     vol.Driver,
		Mountpoint: vol.Mountpoint,
		Scope:      vol.Scope,
		Labels:     maps.Clone(vol.Labels),
		Options:    maps.Clone(vol.Options),
	}
}

func (Snapshot *VolumeIdentity) matches(vol volume.Volume) bool {
	return Snapshot != nil &&
		Snapshot.Name == vol.Name &&
		Snapshot.CreatedAt == vol.CreatedAt &&
		Snapshot.Driver == vol.Driver &&
		Snapshot.Mountpoint == vol.Mountpoint &&
		Snapshot.Scope == vol.Scope &&
		maps.Equal(Snapshot.Labels, vol.Labels) &&
		maps.Equal(Snapshot.Options, vol.Options)
}
