package bundle

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"

	"github.com/moby/moby/api/types/container"
	"github.com/opencontainers/go-digest"
	oci "github.com/opencontainers/image-spec/specs-go/v1"
)

type imageMember struct{ offset, size int64 }

type imageProof struct {
	file       *os.File
	members    map[string]imageMember
	jsonBudget *backupByteBudget
	edges      map[digest.Digest][]digest.Digest
	configs    map[digest.Digest]oci.Platform
	roots      []digest.Digest
}

// ImageConfig returns the content-addressed configuration and platform of the
// inspected container's image in an Engine save archive. It checks Docker
// manifest entries and OCI descriptor chains without relying on a mutable tag.
func ImageConfig(ctx context.Context, filename string, source container.InspectResponse) (digest.Digest, oci.Platform, error) {
	var none oci.Platform
	if err := ctx.Err(); err != nil {
		return "", none, err
	}
	file, err := os.Open(filename)
	if err != nil {
		return "", none, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", none, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxBackupArchiveFileBytes {
		return "", none, mediaErrorf(ErrLimit, "invalid Engine image archive size or type")
	}
	p := imageProof{file: file, members: make(map[string]imageMember), jsonBudget: newBackupByteBudget("image JSON", maxBackupJSONTotalBytes), edges: make(map[digest.Digest][]digest.Digest), configs: make(map[digest.Digest]oci.Platform)}
	if err := p.indexMembers(ctx, info.Size()); err != nil {
		return "", none, err
	}
	if err := p.readDocker(ctx); err != nil {
		return "", none, err
	}
	if err := p.readOCI(ctx); err != nil {
		return "", none, err
	}
	fromImage := p.configsUnder(digest.Digest(source.Image))
	var fromManifest map[digest.Digest]bool
	var wanted oci.Platform
	if d := source.ImageManifestDescriptor; d != nil {
		fromManifest = p.configsUnder(d.Digest)
		if d.Platform != nil {
			wanted = *d.Platform
		}
	}
	if wanted.OS == "" {
		wanted.OS, _, _ = strings.Cut(source.Platform, "/")
	}
	var result digest.Digest
	for id, platform := range p.configs {
		// When both source identities survived export, they must agree on the
		// same config. Classic archives may carry only the config itself.
		if !fromImage[id] && !fromManifest[id] || len(fromImage) > 0 && !fromImage[id] || len(fromManifest) > 0 && !fromManifest[id] {
			continue
		}
		if wanted.OS != "" && platform.OS != wanted.OS || wanted.Architecture != "" && wanted.Architecture != platform.Architecture || wanted.Variant != "" && platform.Variant != "" && platform.Variant != wanted.Variant {
			continue
		}
		if result != "" && result != id {
			return "", none, errors.New("ambiguous source image platform in Engine archive")
		}
		result = id
	}
	if result == "" {
		return "", none, errors.New("image archive does not prove the source container image identity and platform")
	}
	return result, p.configs[result], nil
}

func (p *imageProof) indexMembers(ctx context.Context, size int64) error {
	budget := backupTarBudget{maxExpanded: maxBackupArchiveFileBytes}
	r := tar.NewReader(p.file)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read Engine image archive: %w", err)
		}
		regular := h.Typeflag == tar.TypeReg
		if err := budget.Add(h.Name, h.Size, regular); err != nil {
			return err
		}
		if !regular {
			continue
		}
		name := path.Clean(h.Name)
		if _, exists := p.members[name]; exists {
			return fmt.Errorf("duplicate image archive member %q", name)
		}
		pos, err := p.file.Seek(0, io.SeekCurrent)
		if err != nil {
			return err
		}
		if h.Size > size-pos {
			return io.ErrUnexpectedEOF
		}
		p.members[name] = imageMember{pos, h.Size}
	}
}

func (p *imageProof) metadata(name string, expected digest.Digest, value any) error {
	m, ok := p.members[name]
	if !ok {
		return fmt.Errorf("missing image metadata %q", name)
	}
	if m.size > maxBackupResourceJSONBytes {
		return mediaErrorf(ErrLimit, "image metadata %q exceeds limit", name)
	}
	if err := p.jsonBudget.Add(m.size); err != nil {
		return err
	}
	data := make([]byte, m.size)
	if _, err := p.file.ReadAt(data, m.offset); err != nil {
		return err
	}
	if expected != "" && digest.FromBytes(data) != expected {
		return fmt.Errorf("image metadata digest mismatch: %s", name)
	}
	if err := validateBackupJSONStructure(data); err != nil {
		return err
	}
	return json.Unmarshal(data, value)
}

func blobName(d digest.Digest) string {
	if d.Validate() != nil || d.Algorithm() != digest.SHA256 {
		return ""
	}
	return "blobs/sha256/" + d.Encoded()
}

func (p *imageProof) readDocker(ctx context.Context) error {
	if _, ok := p.members["manifest.json"]; !ok {
		return nil
	}
	var all []struct {
		Config string
		Layers []string
	}
	if err := p.metadata("manifest.json", "", &all); err != nil {
		return err
	}
	for _, image := range all {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := path.Clean(image.Config)
		id := digest.Digest("sha256:" + strings.TrimSuffix(path.Base(name), ".json"))
		if blobName(id) == "" {
			return fmt.Errorf("invalid archived image config name %q", name)
		}
		for _, layer := range image.Layers {
			if _, ok := p.members[path.Clean(layer)]; !ok {
				return fmt.Errorf("missing archived image layer %q", layer)
			}
		}
		var platform oci.Platform
		if err := p.metadata(name, id, &platform); err != nil {
			return err
		}
		if platform.OS != "" && platform.Architecture != "" {
			p.configs[id] = platform
		}
		p.roots = append(p.roots, id)
	}
	return nil
}

func (p *imageProof) readOCI(ctx context.Context) error {
	if _, ok := p.members["index.json"]; !ok {
		return nil
	}
	var index oci.Index
	if err := p.metadata("index.json", "", &index); err != nil {
		return err
	}
	queue := make([]digest.Digest, 0, len(index.Manifests))
	for _, desc := range index.Manifests {
		queue = append(queue, desc.Digest)
	}
	p.roots = append(p.roots, queue...)
	seen := make(map[digest.Digest]bool)
	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		id := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if seen[id] {
			continue
		}
		seen[id] = true
		name := blobName(id)
		if name == "" {
			return fmt.Errorf("invalid image descriptor digest %q", id)
		}
		if _, ok := p.members[name]; !ok {
			continue
		} // indexes can reference foreign platforms absent locally
		if _, ok := p.configs[id]; ok {
			continue
		}
		var node struct {
			oci.Platform
			SchemaVersion int
			Manifests     []oci.Descriptor
			Config        struct{ Digest digest.Digest }
			Layers        []oci.Descriptor
		}
		if err := p.metadata(name, id, &node); err != nil {
			return err
		}
		if node.OS != "" && node.Architecture != "" {
			p.configs[id] = node.Platform
			continue
		}
		if node.SchemaVersion != 2 {
			continue
		}
		for _, child := range node.Manifests {
			p.edges[id] = append(p.edges[id], child.Digest)
		}
		if node.Config.Digest != "" {
			complete := true
			for _, layer := range node.Layers {
				if _, ok := p.members[blobName(layer.Digest)]; !ok {
					complete = false
					break
				}
			}
			if complete {
				p.edges[id] = append(p.edges[id], node.Config.Digest)
			}
		}
		queue = append(queue, p.edges[id]...)
	}
	return nil
}

func (p *imageProof) reachable(queue []digest.Digest) map[digest.Digest]bool {
	pending := append([]digest.Digest(nil), queue...)
	seen := make(map[digest.Digest]bool)
	for len(pending) > 0 {
		id := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if !seen[id] {
			seen[id] = true
			pending = append(pending, p.edges[id]...)
		}
	}
	return seen
}

func (p *imageProof) configsUnder(anchor digest.Digest) map[digest.Digest]bool {
	out := make(map[digest.Digest]bool)
	if anchor == "" || !p.reachable(p.roots)[anchor] {
		return out
	}
	under := p.reachable([]digest.Digest{anchor})
	for id := range p.configs {
		if under[id] {
			out[id] = true
		}
	}
	return out
}
