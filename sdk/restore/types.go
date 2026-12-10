package restore

import (
	"context"
	"io"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/api/types/volume"
)

type Engine interface {
	DaemonID(context.Context) (string, error)
	ListContainers(ctx context.Context, all bool) ([]container.Summary, error)
	InspectContainer(ctx context.Context, name string) (container.InspectResponse, error)
	LoadImage(ctx context.Context, inputFile string, output io.Writer) error
	ImageExists(ctx context.Context, ref string) (bool, error)
	InspectNetwork(ctx context.Context, name string) (network.Inspect, error)
	CreateNetwork(ctx context.Context, inspect network.Inspect) error
	InspectVolume(ctx context.Context, name string) (volume.Volume, error)
	CreateVolume(ctx context.Context, vol volume.Volume) error
	ContainerExists(ctx context.Context, name string) (bool, error)
	RemoveContainer(ctx context.Context, name string) error
	StopContainer(ctx context.Context, id string) error
	RenameContainer(ctx context.Context, id, name string) error
	CreateContainer(ctx context.Context, inspect container.InspectResponse, name string) (string, error)
	StartContainer(ctx context.Context, id string) error
	WaitContainerReady(ctx context.Context, id string, requireHealthy bool) error
}

type RestorePlanReport struct {
	Source         string                 `json:"source"`
	DockerEndpoint string                 `json:"docker_endpoint"`
	Checksum       string                 `json:"checksum"`
	Signature      string                 `json:"signature"`
	ContainerCount int                    `json:"container_count"`
	Options        RestorePlanOptions     `json:"options"`
	Containers     []RestoreContainerPlan `json:"containers"`
	Summary        RestorePlanSummary     `json:"summary"`
	Warnings       []string               `json:"warnings,omitempty"`
}

type RestorePlanOptions struct {
	Replace              bool   `json:"replace"`
	NoStart              bool   `json:"no_start"`
	Name                 string `json:"name,omitempty"`
	AllowDangerousConfig bool   `json:"allow_dangerous_config"`
}

type RestorePlanSummary struct {
	ImagesToLoad        int `json:"images_to_load"`
	ImagesPresent       int `json:"images_present"`
	NetworksToCreate    int `json:"networks_to_create"`
	NetworksPresent     int `json:"networks_present"`
	NetworksDifferent   int `json:"networks_different"`
	VolumesToCreate     int `json:"volumes_to_create"`
	VolumesPresent      int `json:"volumes_present"`
	VolumesDifferent    int `json:"volumes_different"`
	ContainersToCreate  int `json:"containers_to_create"`
	ContainersToReplace int `json:"containers_to_replace"`
	ContainerConflicts  int `json:"container_conflicts"`
	PortConflicts       int `json:"port_conflicts"`
	Warnings            int `json:"warnings"`
	UnsafeContainers    int `json:"unsafe_containers"`
}

type RestoreContainerPlan struct {
	ContainerName string                `json:"container_name"`
	SourceName    string                `json:"source_name,omitempty"`
	EntryDir      string                `json:"entry_dir"`
	Image         RestoreImagePlan      `json:"image"`
	Networks      []RestoreResourcePlan `json:"networks,omitempty"`
	Volumes       []RestoreResourcePlan `json:"volumes,omitempty"`
	Ports         []string              `json:"ports,omitempty"`
	PortConflicts []RestorePortConflict `json:"port_conflicts,omitempty"`
	Container     RestoreTargetPlan     `json:"container"`
	Actions       []string              `json:"actions,omitempty"`
	Warnings      []string              `json:"warnings,omitempty"`
	UnsafeConfig  []string              `json:"unsafe_config,omitempty"`
}

type RestoreImagePlan struct {
	ImageProof  *ImageProof `json:"image_proof,omitempty"`
	ExpectedID  string      `json:"expected_id,omitempty"`
	CurrentID   string      `json:"current_id,omitempty"`
	Ref         string      `json:"ref,omitempty"`
	Archive     string      `json:"archive,omitempty"`
	Exists      bool        `json:"exists"`
	Action      string      `json:"action"`
	Error       string      `json:"error,omitempty"`
	ArchivePath string      `json:"archive_path,omitempty"`
}

type RestoreResourcePlan struct {
	DataAvailability string   `json:"data_availability,omitempty"`
	Name             string   `json:"name"`
	File             string   `json:"file,omitempty"`
	Exists           bool     `json:"exists"`
	Different        bool     `json:"different,omitempty"`
	Action           string   `json:"action"`
	Differences      []string `json:"differences,omitempty"`
	Error            string   `json:"error,omitempty"`
}

type RestoreTargetPlan struct {
	Exists bool   `json:"exists"`
	Action string `json:"action"`
}

type RestorePortConflict struct {
	Port      string `json:"port"`
	Container string `json:"container"`
}
