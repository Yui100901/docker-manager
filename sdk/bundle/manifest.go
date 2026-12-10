package bundle

type Tool struct {
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	BuildDate string `json:"build_date"`
	GoVersion string `json:"go_version"`
	GOOS      string `json:"goos"`
	GOARCH    string `json:"goarch"`
}

const (
	backupManifestName  = "manifest.json"
	backupInspectName   = "container.inspect.json"
	backupComposeName   = "docker-compose.yml"
	backupReadmeName    = "README.md"
	backupRestoreName   = "restore.sh"
	backupChecksumName  = "checksums.txt"
	backupSignatureName = "checksums.txt.sig"
	backupRoot          = "docker-backups"
)

// Manifest keeps the current batch-friendly containers list while still
// accepting the legacy top-level single-container fields during restore.
type Manifest struct {
	Version        int         `json:"version"`
	CreatedAt      string      `json:"created_at"`
	Tool           Tool        `json:"tool,omitempty"`
	SourcePlatform string      `json:"source_platform,omitempty"`
	Containers     []Container `json:"containers,omitempty"`

	ContainerName string        `json:"container_name,omitempty"`
	SourceName    string        `json:"source_name,omitempty"`
	Image         string        `json:"image,omitempty"`
	ImageArchive  string        `json:"image_archive,omitempty"`
	InspectFile   string        `json:"inspect_file,omitempty"`
	ComposeFile   string        `json:"compose_file,omitempty"`
	Networks      []ResourceRef `json:"networks,omitempty"`
	Volumes       []ResourceRef `json:"volumes,omitempty"`
}

type Container struct {
	ContainerName string        `json:"container_name"`
	SourceName    string        `json:"source_name"`
	Path          string        `json:"path,omitempty"`
	Image         string        `json:"image,omitempty"`
	ImageArchive  string        `json:"image_archive,omitempty"`
	InspectFile   string        `json:"inspect_file"`
	ComposeFile   string        `json:"compose_file"`
	Networks      []ResourceRef `json:"networks,omitempty"`
	Volumes       []ResourceRef `json:"volumes,omitempty"`
	Mounts        []MountRef    `json:"mounts,omitempty"`
	Devices       []DeviceRef   `json:"devices,omitempty"`
}

type ResourceRef struct {
	Name string `json:"name"`
	File string `json:"file"`
}

type MountRef struct {
	Type             string `json:"type"`
	Name             string `json:"name,omitempty"`
	Source           string `json:"source,omitempty"`
	Destination      string `json:"destination,omitempty"`
	Driver           string `json:"driver,omitempty"`
	Mode             string `json:"mode,omitempty"`
	RW               bool   `json:"rw"`
	Propagation      string `json:"propagation,omitempty"`
	Verification     string `json:"verification,omitempty"`
	HostPathExists   *bool  `json:"host_path_exists,omitempty"`
	HostPathReadable *bool  `json:"host_path_readable,omitempty"`
	HostPathWritable *bool  `json:"host_path_writable,omitempty"`
	Warning          string `json:"warning,omitempty"`
}

type DeviceRef struct {
	Type              string `json:"type"`
	PathOnHost        string `json:"path_on_host,omitempty"`
	PathInContainer   string `json:"path_in_container,omitempty"`
	CgroupPermissions string `json:"cgroup_permissions,omitempty"`
	Verification      string `json:"verification,omitempty"`
	HostPathExists    *bool  `json:"host_path_exists,omitempty"`
	Warning           string `json:"warning,omitempty"`
}
