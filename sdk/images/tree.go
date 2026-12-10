package images

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/moby/moby/api/types/image"
)

type ImageTreeReport struct {
	DockerEndpoint string           `json:"docker_endpoint"`
	ImageRef       string           `json:"image_ref"`
	ID             string           `json:"id"`
	RepoTags       []string         `json:"repo_tags,omitempty"`
	RepoDigests    []string         `json:"repo_digests,omitempty"`
	Platform       string           `json:"platform,omitempty"`
	Created        string           `json:"created,omitempty"`
	Size           int64            `json:"size"`
	RootFSType     string           `json:"rootfs_type,omitempty"`
	RootFSLayers   []string         `json:"rootfs_layers,omitempty"`
	HistorySize    int64            `json:"history_size"`
	LayerCount     int              `json:"layer_count"`
	MetadataCount  int              `json:"metadata_count"`
	LocalRefs      ImageLocalRefs   `json:"local_refs,omitempty"`
	UsedBy         []ImageUsageRef  `json:"used_by_containers,omitempty"`
	History        []ImageLayerInfo `json:"history"`
	LargestLayers  []ImageLayerInfo `json:"largest_layers,omitempty"`
}

type ImageLocalRefs struct {
	ID          string   `json:"id,omitempty"`
	RepoTags    []string `json:"repo_tags,omitempty"`
	RepoDigests []string `json:"repo_digests,omitempty"`
}

type ImageUsageRef struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Image   string `json:"image,omitempty"`
	ImageID string `json:"image_id,omitempty"`
	State   string `json:"state,omitempty"`
	Status  string `json:"status,omitempty"`
}

type ImageLayerInfo struct {
	Index       int      `json:"index"`
	ID          string   `json:"id"`
	Created     string   `json:"created,omitempty"`
	CreatedBy   string   `json:"created_by,omitempty"`
	Size        int64    `json:"size"`
	SizePercent float64  `json:"size_percent,omitempty"`
	Tags        []string `json:"tags,omitempty"`
	Comment     string   `json:"comment,omitempty"`
	Metadata    bool     `json:"metadata"`
}

// Tree reads an immutable snapshot by the ID returned from inspecting the reference.
func (e Engine) Tree(ctx context.Context, ref string, top int) (ImageTreeReport, error) {
	if e.Client == nil {
		return ImageTreeReport{}, fmt.Errorf("image engine required")
	}
	info, err := e.Client.ImageInspect(ctx, ref)
	if err != nil {
		return ImageTreeReport{}, err
	}
	if info.ID == "" {
		return ImageTreeReport{}, fmt.Errorf("inspect image %s: missing ID", ref)
	}
	history, err := e.Client.ImageHistory(ctx, info.ID)
	if err != nil {
		return ImageTreeReport{}, err
	}
	return BuildTree(e.Client.DaemonHost(), ref, info.InspectResponse, history.Items, top), nil
}

func BuildTree(endpoint, imageRef string, inspect image.InspectResponse, history []image.HistoryResponseItem, top int) ImageTreeReport {
	report := ImageTreeReport{
		DockerEndpoint: endpoint,
		ImageRef:       imageRef,
		ID:             normalizeImageID(inspect.ID),
		RepoTags:       sortedStrings(inspect.RepoTags),
		RepoDigests:    sortedStrings(inspect.RepoDigests),
		Platform:       imagePlatform(inspect),
		Created:        inspect.Created,
		Size:           inspect.Size,
		RootFSType:     inspect.RootFS.Type,
		RootFSLayers:   append([]string(nil), inspect.RootFS.Layers...),
	}

	ordered := append([]image.HistoryResponseItem(nil), history...)
	reverseHistory(ordered)
	for i, item := range ordered {
		layer := ImageLayerInfo{
			Index:       i + 1,
			ID:          normalizeLayerID(item.ID),
			Created:     formatUnixTime(item.Created),
			CreatedBy:   cleanCreatedBy(item.CreatedBy),
			Size:        item.Size,
			SizePercent: sizePercent(item.Size, inspect.Size),
			Tags:        sortedStrings(item.Tags),
			Comment:     item.Comment,
			Metadata:    isMetadataLayer(item),
		}
		if item.Size > 0 {
			report.HistorySize += item.Size
		}
		if layer.Metadata {
			report.MetadataCount++
		} else {
			report.LayerCount++
		}
		report.History = append(report.History, layer)
	}

	report.LargestLayers = largestImageLayers(report.History, top)
	return report
}

func largestImageLayers(layers []ImageLayerInfo, top int) []ImageLayerInfo {
	if top <= 0 {
		return nil
	}
	candidates := make([]ImageLayerInfo, 0, len(layers))
	for _, layer := range layers {
		if layer.Size <= 0 {
			continue
		}
		candidates = append(candidates, layer)
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].Size == candidates[j].Size {
			return candidates[i].Index < candidates[j].Index
		}
		return candidates[i].Size > candidates[j].Size
	})
	if len(candidates) > top {
		candidates = candidates[:top]
	}
	return candidates
}

func reverseHistory(history []image.HistoryResponseItem) {
	for i, j := 0, len(history)-1; i < j; i, j = i+1, j-1 {
		history[i], history[j] = history[j], history[i]
	}
}

func normalizeLayerID(id string) string {
	if id == "" || id == "<missing>" {
		return "<missing>"
	}
	return strings.TrimPrefix(id, "sha256:")
}

func normalizeImageID(id string) string {
	return strings.TrimPrefix(strings.TrimSpace(id), "sha256:")
}

func isMetadataLayer(item image.HistoryResponseItem) bool {
	return item.Size == 0
}

func cleanCreatedBy(value string) string {
	value = strings.TrimSpace(value)
	value = strings.TrimPrefix(value, "/bin/sh -c #(nop) ")
	value = strings.TrimPrefix(value, "/bin/sh -c ")
	if value == "" {
		return "<unknown>"
	}
	return value
}

func imagePlatform(inspect image.InspectResponse) string {
	platform := inspect.Os
	if platform == "" {
		platform = "unknown"
	}
	if inspect.Architecture != "" {
		platform += "/" + inspect.Architecture
	}
	if inspect.Variant != "" {
		platform += "/" + inspect.Variant
	}
	return platform
}

func formatUnixTime(created int64) string {
	if created <= 0 {
		return ""
	}
	return time.Unix(created, 0).UTC().Format(time.RFC3339)
}

func sizePercent(size, total int64) float64 {
	if size <= 0 || total <= 0 {
		return 0
	}
	return float64(size) / float64(total) * 100
}

func sortedStrings(values []string) []string {
	out := append([]string(nil), values...)
	sort.Strings(out)
	return out
}
