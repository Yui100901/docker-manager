package images

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/moby/moby/client"
	digest "github.com/opencontainers/go-digest"
	oci "github.com/opencontainers/image-spec/specs-go/v1"
)

// Manifest resolves and verifies the selected platform. The returned digest identifies
// the requested tag or pinned reference, including its index when multi-platform.
func (r Registry) Manifest(ctx context.Context, repository, ref string, platform oci.Platform) (oci.Manifest, digest.Digest, error) {
	opts := ExportOptions{Platform: platform}
	if err := opts.limits(); err != nil {
		return oci.Manifest{}, "", err
	}
	m, _, id, err := r.resolve(ctx, repository, ref, platform, opts.MaxMetadata)
	if err != nil {
		return m, "", err
	}
	if _, _, err := r.readConfig(ctx, repository, m, opts); err != nil {
		return oci.Manifest{}, "", err
	}
	return m, id, nil
}

type PushTarget struct {
	// Reference is the tag understood by the daemon. Repository and Tag identify
	// the same image via Registry, which can have a different reachable address.
	Reference, Repository, Tag string
	Registry                   Registry
	// EngineAuth is the encoded X-Registry-Auth value passed to the Engine.
	EngineAuth string
}
type TransferItem struct {
	Repository, Ref, LocalTag string
	Push                      *PushTarget
}
type TransferResult struct {
	ItemIndex       int
	Repository, Ref string
	Archive         ExportResult
	Loaded          Receipt
	Pushed          Receipt
	Stage           string
	Err             error
}

// TransferBatch exports each platform-specific image into private scratch storage,
// then loads it into the selected Engine. Optional pushes are verified against
// the target registry. Failures on individual items do not skip subsequent items.
func (r Registry) TransferBatch(ctx context.Context, items []TransferItem, dst Engine, opts ExportOptions, output io.Writer) ([]TransferResult, error) {
	results := make([]TransferResult, 0, len(items))
	var failures []error
	for i, item := range items {
		result := TransferResult{ItemIndex: i, Repository: item.Repository, Ref: item.Ref, Stage: "export"}
		result.Err = r.transfer(ctx, item, dst, opts, output, &result)
		if result.Err != nil {
			failures = append(failures, fmt.Errorf("%s:%s %s: %w", item.Repository, item.Ref, result.Stage, result.Err))
		}
		results = append(results, result)
	}
	return results, errors.Join(failures...)
}

func (r Registry) transfer(ctx context.Context, item TransferItem, dst Engine, opts ExportOptions, output io.Writer, result *TransferResult) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if dst.Client == nil {
		return errors.New("destination engine required")
	}
	if item.Push != nil && (item.Push.Reference == "" || item.Push.Repository == "" || item.Push.Tag == "" || item.Push.Registry.BaseURL == "") {
		return errors.New("incomplete push target")
	}
	f, err := os.CreateTemp(opts.TempDir, "dm-transfer-*.tar")
	if err != nil {
		return err
	}
	defer func() { f.Close(); os.Remove(f.Name()) }()
	result.Archive, err = r.Export(ctx, item.Repository, item.Ref, item.LocalTag, f, opts)
	if err != nil {
		return err
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	result.Stage = "load"
	result.Loaded, err = dst.Load(ctx, f, output)
	if err != nil {
		return err
	}
	localID, err := dst.VerifyLoaded(ctx, item.LocalTag, result.Archive.ImageID, opts)
	if err != nil {
		return err
	}
	result.Loaded.ImageID = localID
	if t := item.Push; t != nil {
		result.Stage = "tag"
		if _, err := dst.Client.ImageTag(ctx, client.ImageTagOptions{Source: localID, Target: t.Reference}); err != nil {
			return err
		}
		result.Stage = "push"
		result.Pushed, err = dst.Push(ctx, t.Reference, t.EngineAuth, output)
		if err != nil {
			return err
		}
		result.Stage = "verify"
		manifest, id, err := t.Registry.Manifest(ctx, t.Repository, t.Tag, opts.Platform)
		if err != nil {
			return err
		}
		if manifest.Config.Digest != result.Archive.ImageID {
			return errors.New("target registry config differs from verified image")
		}
		if result.Pushed.ManifestDigest != "" && result.Pushed.ManifestDigest != id {
			return errors.New("target registry manifest differs from push receipt")
		}
		result.Pushed.ManifestDigest = id
	}
	result.Stage = "complete"
	return nil
}
