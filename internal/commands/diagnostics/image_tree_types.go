package diagnostics

import (
	"docker-manager/internal/commandflags"

	shared "github.com/Yui100901/docker-manager/sdk/images"
)

type ImageTreeOptions struct {
	NoTrunc bool
	Top     int
	commandflags.FormatOptions
}

type ImageTreeReport shared.ImageTreeReport
type ImageLocalRefs = shared.ImageLocalRefs
type ImageUsageRef = shared.ImageUsageRef
type ImageLayerInfo = shared.ImageLayerInfo
