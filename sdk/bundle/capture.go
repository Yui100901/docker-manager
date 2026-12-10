package bundle

import (
	"archive/tar"
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Yui100901/docker-manager/sdk/images"
	"github.com/Yui100901/docker-manager/sdk/runconfig"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	moby "github.com/moby/moby/client"
	"go.yaml.in/yaml/v3"
)

// CaptureOptions configures backup creation on one explicitly selected Engine.
// MaxBytes bounds the combined uncompressed files in the capture tree. A zero
// value uses the format's existing expanded-size limit. StagingDir is the
// parent of a private temporary directory holding inspect data and image tars.
type CaptureOptions struct {
	PackOptions
	OmitImages bool
	MaxBytes   int64
	StagingDir string
}

// Capture writes a format v1 backup and returns the committed archive or first
// part. References are explicit container names or IDs on client. Multiple
// containers produce a merged manifest. Named volumes carry metadata only.
// Inspect and Compose files can contain the execution environment and secrets.
func Capture(ctx context.Context, client *moby.Client, refs []string, target string, opts CaptureOptions) (entry string, err error) {
	if client == nil || target == "" {
		return "", errors.New("capture requires an Engine client and output path")
	}
	if err = ctx.Err(); err != nil {
		return "", err
	}
	if len(refs) == 0 || len(refs) > maxBackupContainers {
		return "", fmt.Errorf("capture requires 1 to %d containers", maxBackupContainers)
	}
	if opts.MaxBytes == 0 {
		opts.MaxBytes = maxBackupArchiveExpandedBytes
	}
	if opts.MaxBytes < 1 || opts.MaxBytes > maxBackupArchiveExpandedBytes {
		return "", errors.New("invalid capture byte limit")
	}
	root, err := os.MkdirTemp(opts.StagingDir, "dm-capture-*")
	if err != nil {
		return "", err
	}
	defer func() {
		if e := os.RemoveAll(root); e != nil {
			err = errors.Join(err, fmt.Errorf("remove capture staging: %w", e))
		}
	}()
	c := captureWriter{client: client, bytes: newBackupByteBudget("capture", opts.MaxBytes), jsonBytes: newBackupByteBudget("capture JSON", maxBackupJSONTotalBytes)}
	m := Manifest{Version: 1, CreatedAt: time.Now().UTC().Format(time.RFC3339)}
	ids := make(map[string]string, len(refs))
	seen := make(map[string]bool, len(refs))
	for i, ref := range refs {
		if strings.TrimSpace(ref) == "" {
			return "", errors.New("empty capture container reference")
		}
		result, e := client.ContainerInspect(ctx, ref, moby.ContainerInspectOptions{})
		if e != nil {
			return "", e
		}
		v := result.Container
		name := strings.TrimPrefix(v.Name, "/")
		if v.ID == "" || name == "" || v.Config == nil || v.Config.Image == "" || v.Image == "" {
			return "", fmt.Errorf("incomplete inspect for container %q", ref)
		}
		if seen[v.ID] || ids[name] != "" {
			return "", fmt.Errorf("duplicate capture container %q", name)
		}
		if i == 0 {
			m.SourcePlatform = v.Platform
			if d := v.ImageManifestDescriptor; d != nil && d.Platform != nil && d.Platform.OS != "" && d.Platform.Architecture != "" {
				m.SourcePlatform = d.Platform.OS + "/" + d.Platform.Architecture
			}
		}
		seen[v.ID] = true
		ids[name] = v.ID
		rel := ""
		if len(refs) > 1 {
			rel = fmt.Sprintf("containers/%05d", i+1)
		}
		containerDir := filepath.Join(root, filepath.FromSlash(rel))
		captured, e := c.container(ctx, containerDir, ref, v, opts.OmitImages)
		if e != nil {
			return "", fmt.Errorf("capture container %s: %w", name, e)
		}
		captured.Path = rel
		m.Containers = append(m.Containers, captured)
	}
	// A name can be reassigned during export. Only seal media when it still
	// denotes the immutable container inspected for this backup.
	for _, e := range m.Containers {
		v, readErr := client.ContainerInspect(ctx, e.ContainerName, moby.ContainerInspectOptions{})
		if readErr != nil {
			return "", readErr
		}
		if v.Container.ID != ids[e.ContainerName] {
			return "", fmt.Errorf("container %s changed during capture", e.ContainerName)
		}
	}
	if err = c.json(root, backupManifestName, m, maxBackupManifestJSONBytes); err != nil {
		return "", err
	}
	return Pack(ctx, root, target, opts.PackOptions)
}

type captureWriter struct {
	client           *moby.Client
	bytes, jsonBytes *backupByteBudget
	refs             int
}

func (c *captureWriter) json(dir, rel string, value any, limit int64) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	n := int64(len(data))
	if n > limit {
		return fmt.Errorf("%s exceeds JSON limit", rel)
	}
	if err = c.jsonBytes.Add(n); err != nil {
		return err
	}
	return c.write(dir, rel, data)
}
func (c *captureWriter) write(dir, rel string, data []byte) error {
	if err := c.bytes.Add(int64(len(data))); err != nil {
		return err
	}
	return writePrivateBackupFile(filepath.Join(dir, filepath.FromSlash(rel)), data, 0600)
}

func (c *captureWriter) container(ctx context.Context, dir, ref string, v container.InspectResponse, omitImages bool) (Container, error) {
	e := Container{ContainerName: strings.TrimPrefix(v.Name, "/"), SourceName: ref, Image: v.Config.Image, InspectFile: backupInspectName, ComposeFile: backupComposeName}
	if err := c.json(dir, e.InspectFile, v, maxBackupInspectJSONBytes); err != nil {
		return e, err
	}
	parsed, err := runconfig.Normalize(ctx, v, runconfig.Options{PreserveVolumes: true})
	if err != nil {
		return e, err
	}
	compose := runconfig.ComposeFile{Services: map[string]runconfig.ComposeService{parsed.Name: parsed.Compose}, Volumes: map[string]any{}, Networks: map[string]any{}}
	volumes := map[string]bool{}
	for _, m := range v.Mounts {
		e.Mounts = append(e.Mounts, MountRef{Type: string(m.Type), Name: m.Name, Source: m.Source, Destination: m.Destination, Driver: m.Driver, Mode: m.Mode, RW: m.RW, Propagation: string(m.Propagation)})
		if m.Type == mount.TypeVolume && m.Name != "" {
			volumes[m.Name] = true
			compose.Volumes[m.Name] = map[string]any{}
		}
	}
	if v.HostConfig != nil {
		for _, d := range v.HostConfig.Devices {
			e.Devices = append(e.Devices, DeviceRef{PathOnHost: d.PathOnHost, PathInContainer: d.PathInContainer, CgroupPermissions: d.CgroupPermissions})
		}
	}
	if v.NetworkSettings != nil {
		for _, name := range slices.Sorted(maps.Keys(v.NetworkSettings.Networks)) {
			if name == "" || name == "bridge" || name == "host" || name == "none" || name == "default" || strings.HasPrefix(name, "container:") {
				continue
			}
			net, err := c.client.NetworkInspect(ctx, name, moby.NetworkInspectOptions{})
			if err != nil {
				return e, err
			}
			expected := v.NetworkSettings.Networks[name]
			if net.Network.Name != name || expected != nil && expected.NetworkID != "" && net.Network.ID != expected.NetworkID {
				return e, fmt.Errorf("network identity changed for %s", name)
			}
			resource, err := c.resource(dir, "networks", name, net.Network)
			if err != nil {
				return e, err
			}
			e.Networks = append(e.Networks, resource)
			compose.Networks[name] = map[string]any{}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(volumes)) {
		vol, err := c.client.VolumeInspect(ctx, name, moby.VolumeInspectOptions{})
		if err != nil {
			return e, err
		}
		if vol.Volume.Name != name {
			return e, fmt.Errorf("volume identity changed for %s", name)
		}
		resource, err := c.resource(dir, "volumes", name, vol.Volume)
		if err != nil {
			return e, err
		}
		e.Volumes = append(e.Volumes, resource)
	}
	data, err := yaml.Marshal(compose)
	if err != nil {
		return e, err
	}
	if err = c.write(dir, e.ComposeFile, data); err != nil {
		return e, err
	}
	if !omitImages {
		e.ImageArchive = "images/image.tar"
		if err = c.image(ctx, filepath.Join(dir, filepath.FromSlash(e.ImageArchive)), e.Image, v.Image); err != nil {
			return e, err
		}
	}
	return e, nil
}

func (c *captureWriter) resource(dir, kind, name string, value any) (ResourceRef, error) {
	c.refs++
	if c.refs > maxBackupResourceRefs {
		return ResourceRef{}, errors.New("capture exceeds resource reference limit")
	}
	// Use a generated path for archive entries so resource names cannot escape
	// the staging root or collide after case folding on Windows.
	r := ResourceRef{Name: name, File: fmt.Sprintf("%s/%06d.json", kind, c.refs)}
	return r, c.json(dir, r.File, value, maxBackupResourceJSONBytes)
}

func (c *captureWriter) image(ctx context.Context, path, ref, id string) error {
	check := func() error {
		img, e := c.client.ImageInspect(ctx, ref)
		if e != nil {
			return e
		}
		if img.ID != id {
			return fmt.Errorf("image reference %s no longer matches the container image", ref)
		}
		return nil
	}
	if err := check(); err != nil {
		return err
	}
	stream, err := (images.Engine{Client: c.client}).OpenSave(ctx, []string{ref})
	if err != nil {
		return err
	}
	defer stream.Close()
	if err = ensurePrivateBackupDirectory(filepath.Dir(path)); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	// Read at most one byte past the remaining budget. A short or interrupted
	// Engine stream never reaches Pack.
	limit := min(c.bytes.limit-c.bytes.used, maxBackupArchiveFileBytes)
	reader := &io.LimitedReader{R: stream, N: limit + 1}
	tee := io.TeeReader(reader, f)
	err = verifyCaptureImage(ctx, tee, id)
	if err == nil {
		err = backupCopyWithContext(ctx, io.Discard, tee)
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		return err
	}
	size := limit + 1 - reader.N
	if size == 0 {
		return errors.New("empty Engine image archive")
	}
	if size > limit {
		return errors.New("capture image exceeds byte limit")
	}
	if err = c.bytes.Add(size); err != nil {
		return err
	}
	return check()
}

// The classic image store addresses configs; the containerd store can address
// OCI indexes/manifests. Verify the requested content and its root reference
// while spooling the Engine's Docker-compatible archive to private storage.
func verifyCaptureImage(ctx context.Context, r io.Reader, id string) error {
	hash, ok := strings.CutPrefix(id, "sha256:")
	if !ok || len(hash) != 64 {
		return fmt.Errorf("unsupported image ID %q", id)
	}
	matches := func(name string) bool { return name == "blobs/sha256/"+hash || name == hash+".json" }
	tr := tar.NewReader(r)
	var namedConfig, identity bool
	var layers, roots []string
	indexes := map[string][]string{}
	members := map[string]bool{}
	for count := int64(0); ; count++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("invalid Docker image archive: %w", err)
		}
		if count >= maxBackupArchiveEntries || len(h.Name) > maxBackupArchivePathBytes {
			return errors.New("image archive exceeds member limit")
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		name := path.Clean(h.Name)
		members[name] = true
		switch {
		case name == "manifest.json":
			if h.Size > maxBackupManifestJSONBytes {
				return errors.New("image manifest exceeds limit")
			}
			var entries []struct {
				Config string
				Layers []string
			}
			if err = json.NewDecoder(tr).Decode(&entries); err != nil {
				return err
			}
			for _, e := range entries {
				if matches(path.Clean(e.Config)) {
					namedConfig = true
				}
				layers = append(layers, e.Layers...)
			}
		case name == "index.json" || matches(name) || strings.HasPrefix(name, "blobs/sha256/") && h.Size <= maxBackupResourceJSONBytes:
			if h.Size > maxBackupResourceJSONBytes {
				return errors.New("image metadata exceeds limit")
			}
			buf := bufio.NewReader(tr)
			prefix, _ := buf.Peek(1)
			if name != "index.json" && !matches(name) && string(prefix) != "{" {
				continue
			}
			data, err := io.ReadAll(buf)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(data)
			digest := hex.EncodeToString(sum[:])
			if matches(name) {
				if digest != hash {
					return errors.New("image identity digest mismatch")
				}
				identity = true
			}
			var index struct{ Manifests []struct{ Digest string } }
			if err = json.Unmarshal(data, &index); err != nil {
				if name == "index.json" {
					return err
				}
				continue
			}
			if len(index.Manifests) == 0 {
				continue
			}
			children := make([]string, 0, len(index.Manifests))
			for _, child := range index.Manifests {
				children = append(children, child.Digest)
			}
			if name == "index.json" {
				roots = children
			} else if name == "blobs/sha256/"+digest {
				indexes["sha256:"+digest] = children
			}
		}
	}
	for _, layer := range layers {
		if !members[path.Clean(layer)] {
			return errors.New("image archive is missing a referenced layer")
		}
	}
	if !identity {
		return errors.New("image archive is missing the container image identity")
	}
	if namedConfig {
		return nil
	}
	visited := map[string]bool{}
	for len(roots) > 0 {
		next := roots[len(roots)-1]
		roots = roots[:len(roots)-1]
		if visited[next] {
			continue
		}
		visited[next] = true
		if next == id {
			return nil
		}
		roots = append(roots, indexes[next]...)
	}
	return errors.New("image identity is not referenced by the Docker or OCI manifest")
}
