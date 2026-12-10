package images

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/distribution/reference"
	"github.com/klauspost/compress/zstd"
	digest "github.com/opencontainers/go-digest"
	oci "github.com/opencontainers/image-spec/specs-go/v1"
)

type Progress struct {
	Stage            string
	Digest           digest.Digest
	Completed, Total int64
}

type ExportOptions struct {
	Platform                              oci.Platform
	TempDir                               string
	MaxMetadata, MaxDownload, MaxExpanded int64
	MaxLayers                             int
	Progress                              func(Progress)
}

// ExportResult.ImageID is the verified config digest, the image identity in
// Docker-save archives. The destination daemon returns its local ID in Receipt.
type ExportResult struct {
	ImageID, ManifestDigest, ReferenceDigest digest.Digest
	Platform                                 oci.Platform
	Layers, DiffIDs                          []digest.Digest
	ExpandedBytes                            int64
}

func (o *ExportOptions) limits() error {
	if o.Platform.OS == "" || o.Platform.Architecture == "" {
		return errors.New("target OS and architecture required")
	}
	if o.MaxMetadata == 0 {
		o.MaxMetadata = 16 << 20
	}
	if o.MaxDownload == 0 {
		o.MaxDownload = 64 << 30
	}
	if o.MaxExpanded == 0 {
		o.MaxExpanded = 128 << 30
	}
	if o.MaxLayers == 0 {
		o.MaxLayers = 1000
	}
	if o.MaxLayers < 1 || o.MaxLayers > 10000 || o.MaxMetadata < 1 || o.MaxMetadata > 16<<20 || o.MaxDownload < 1 || o.MaxDownload > 512<<30 || o.MaxExpanded < 1 || o.MaxExpanded > 1<<40 {
		return errors.New("invalid registry export limits")
	}
	return nil
}

func writeTarFile(ctx context.Context, tw *tar.Writer, name string, size int64, r io.Reader) error {
	if err := tw.WriteHeader(&tar.Header{Name: name, Size: size, Mode: 0644}); err != nil {
		return err
	}
	n, err := Copy(ctx, tw, r)
	if err == nil && n != size {
		err = io.ErrUnexpectedEOF
	}
	return err
}

func validArchiveTag(tag string) bool {
	if len(tag) > 512 || strings.ContainsAny(tag, " \r\n\t@") {
		return false
	}
	// Use the Engine's image reference parser so archive imports see the same name.
	n, err := reference.ParseNormalizedNamed(tag)
	if err != nil {
		return false
	}
	_, ok := n.(reference.Tagged)
	return ok
}

// Export writes a Docker-save archive without contacting a daemon. The caller
// should publish its output only on success. Scratch files contain one compressed
// and one expanded layer at a time and are removed on return.
func (r Registry) Export(ctx context.Context, repository, ref, tag string, dst io.Writer, opts ExportOptions) (ExportResult, error) {
	var result ExportResult
	if err := opts.limits(); err != nil {
		return result, err
	}
	if dst == nil || !validArchiveTag(tag) {
		return result, errors.New("image destination and tag required")
	}
	m, manifestID, refID, err := r.resolve(ctx, repository, ref, opts.Platform, opts.MaxMetadata)
	if err != nil {
		return result, err
	}
	if len(m.Layers) > opts.MaxLayers {
		return result, errors.New("too many image layers")
	}
	var total int64
	for _, d := range m.Layers {
		if err = ValidateDescriptor(d, "layer"); err != nil {
			return result, err
		}
		if d.Size > opts.MaxDownload-total {
			return result, errors.New("image exceeds compressed download limit")
		}
		total += d.Size
	}
	config, img, err := r.readConfig(ctx, repository, m, opts)
	if err != nil {
		return result, err
	}
	manifest := DockerManifest(&m, tag)
	manifestBytes, err := json.Marshal([]ArchiveManifest{manifest})
	if err != nil {
		return result, err
	}
	tw := tar.NewWriter(dst)
	if err = writeTarFile(ctx, tw, "manifest.json", int64(len(manifestBytes)), bytes.NewReader(manifestBytes)); err != nil {
		return result, err
	}
	if err = writeTarFile(ctx, tw, manifest.Config, int64(len(config)), bytes.NewReader(config)); err != nil {
		return result, err
	}
	result = ExportResult{ImageID: m.Config.Digest, ManifestDigest: manifestID, ReferenceDigest: refID, Platform: img.Platform, DiffIDs: img.RootFS.DiffIDs}
	seen := make(map[digest.Digest]digest.Digest)
	for i, d := range m.Layers {
		result.Layers = append(result.Layers, d.Digest)
		diffID := img.RootFS.DiffIDs[i]
		if err = diffID.Validate(); err != nil {
			return result, fmt.Errorf("invalid diff ID for layer %d: %w", i, err)
		}
		if prior, exists := seen[d.Digest]; exists {
			if prior != diffID {
				return result, errors.New("inconsistent diff ID for repeated layer")
			}
			continue
		}
		size, err := r.archiveLayer(ctx, repository, d, diffID, tw, opts, opts.MaxExpanded-result.ExpandedBytes)
		if err != nil {
			return result, err
		}
		result.ExpandedBytes += size
		seen[d.Digest] = diffID
	}
	if err = ctx.Err(); err != nil {
		return result, err
	}
	return result, tw.Close()
}

func (r Registry) archiveLayer(ctx context.Context, repo string, d oci.Descriptor, diffID digest.Digest, tw *tar.Writer, opts ExportOptions, remaining int64) (int64, error) {
	blob, err := os.CreateTemp(opts.TempDir, "dm-blob-*")
	if err != nil {
		return 0, err
	}
	defer func() { blob.Close(); os.Remove(blob.Name()) }()
	if err = DownloadBlob(ctx, d, blob, func(ctx context.Context, offset int64) (*http.Response, error) {
		return r.get(ctx, repo, "blobs", d.Digest.String(), offset)
	}, opts.Progress); err != nil {
		return 0, err
	}
	src, err := LayerReader(blob, d.MediaType, remaining)
	if err != nil {
		return 0, err
	}
	defer src.Close()
	layer, err := os.CreateTemp(opts.TempDir, "dm-layer-*")
	if err != nil {
		return 0, err
	}
	defer func() { layer.Close(); os.Remove(layer.Name()) }()
	verifier := diffID.Verifier()
	n, err := Copy(ctx, io.MultiWriter(layer, verifier), io.LimitReader(src, remaining+1))
	if err != nil {
		return n, err
	}
	if n > remaining {
		return n, errors.New("image exceeds expanded layer limit")
	}
	if !verifier.Verified() {
		return n, fmt.Errorf("uncompressed layer digest mismatch: %s", diffID)
	}
	if _, err = layer.Seek(0, io.SeekStart); err != nil {
		return n, err
	}
	if opts.Progress != nil {
		opts.Progress(Progress{"verified", d.Digest, n, n})
	}
	return n, writeTarFile(ctx, tw, LayerPath(d.Digest), n, layer)
}

// LayerReader supports the compressed formats accepted by dm pull and leaves the source open.
func LayerReader(src io.Reader, media string, limit int64) (io.ReadCloser, error) {
	br := bufio.NewReader(src)
	header, err := br.Peek(4)
	if err != nil && err != io.EOF {
		return nil, err
	}
	if bytes.HasPrefix(header, []byte{0x1f, 0x8b}) || strings.HasSuffix(media, "+gzip") || strings.Contains(media, ".tar.gzip") {
		return gzip.NewReader(br)
	}
	if bytes.HasPrefix(header, []byte{0x28, 0xb5, 0x2f, 0xfd}) || strings.HasSuffix(media, "+zstd") || strings.Contains(media, ".tar.zstd") {
		d, err := zstd.NewReader(br, zstd.WithDecoderMaxMemory(uint64(min(max(limit, 8<<20), 256<<20))), zstd.WithDecoderConcurrency(1))
		if err != nil {
			return nil, err
		}
		return d.IOReadCloser(), nil
	}
	return io.NopCloser(br), nil
}

type ExportItem struct {
	Repository, Ref, Tag string
	Output               io.Writer
}
type ItemResult struct {
	Repository, Ref string
	Result          ExportResult
	Err             error
}

// ExportBatch attempts independent items and returns both per-item errors and an overall error.
func (r Registry) ExportBatch(ctx context.Context, items []ExportItem, o ExportOptions) ([]ItemResult, error) {
	results := make([]ItemResult, 0, len(items))
	var errs []error
	for _, item := range items {
		var result ExportResult
		err := ctx.Err()
		if err == nil {
			result, err = r.Export(ctx, item.Repository, item.Ref, item.Tag, item.Output, o)
		}
		results = append(results, ItemResult{item.Repository, item.Ref, result, err})
		if err != nil {
			errs = append(errs, fmt.Errorf("%s:%s: %w", item.Repository, item.Ref, err))
		}
	}
	return results, errors.Join(errs...)
}

func (r Registry) readConfig(ctx context.Context, repository string, m oci.Manifest, opts ExportOptions) ([]byte, oci.Image, error) {
	var img oci.Image
	if err := ValidateDescriptor(m.Config, "image config"); err != nil {
		return nil, img, err
	}
	if m.Config.Size > opts.MaxMetadata || m.Config.Digest.Algorithm() != digest.Canonical {
		return nil, img, errors.New("invalid or oversized config descriptor")
	}
	config, err := r.metadata(ctx, repository, "blobs", m.Config.Digest.String(), m.Config.Size)
	if err != nil {
		return nil, img, err
	}
	if err = VerifyDescriptor(config, m.Config, "image config"); err != nil {
		return nil, img, err
	}
	if err = json.Unmarshal(config, &img); err != nil {
		return nil, img, err
	}
	if img.OS != opts.Platform.OS || img.Architecture != opts.Platform.Architecture || (opts.Platform.Variant != "" && img.Variant != opts.Platform.Variant) {
		return nil, img, fmt.Errorf("config platform %s/%s/%s does not match requested platform", img.OS, img.Architecture, img.Variant)
	}
	if len(img.RootFS.DiffIDs) != len(m.Layers) {
		return nil, img, errors.New("config rootfs layer count differs from manifest")
	}
	return config, img, nil
}
