package restore

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/Yui100901/docker-manager/sdk/bundle"
	"github.com/Yui100901/docker-manager/sdk/images"
	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	digest "github.com/opencontainers/go-digest"
	oci "github.com/opencontainers/image-spec/specs-go/v1"
)

// ImageProof records the portable identity of one platform's image, independently
// of how the source or receiving image store represents its local ID.
type ImageProof struct {
	Config   digest.Digest `json:"config"`
	Platform oci.Platform  `json:"platform"`
}

type imageConfigVerifier interface {
	VerifyImageConfig(context.Context, string, ImageProof) error
}

func (e *MobyEngine) VerifyImageConfig(ctx context.Context, localID string, proof ImageProof) error {
	verified, err := (images.Engine{Client: e.cli}).VerifyLoaded(ctx, localID, proof.Config, images.ExportOptions{Platform: proof.Platform})
	if err == nil && verified != localID {
		return fmt.Errorf("%w: expected immutable image %s, received %s", ErrConflict, localID, verified)
	}
	return err
}

type imageExpectation struct {
	sourceID string
	proof    *ImageProof
}

func expectedImage(ctx context.Context, svc Engine, entryDir string, entry bundle.Container, inspect container.InspectResponse) (imageExpectation, error) {
	want := imageExpectation{sourceID: inspect.Image}
	if inspect.Image == "" && (inspect.ImageManifestDescriptor == nil || inspect.ImageManifestDescriptor.Digest == "") {
		if _, verifies := unwrapEngine(svc).(imageConfigVerifier); verifies {
			return want, fmt.Errorf("%w: container inspect has no immutable image identity", ErrInvalidManifest)
		}
		// Older custom Engine adapters can still display media without image identity.
		return want, nil
	}
	if entry.ImageArchive == "" {
		if want.sourceID == "" {
			want.sourceID = inspect.ImageManifestDescriptor.Digest.String()
		}
		return want, nil
	}
	path, err := bundle.Path(entryDir, entry.ImageArchive)
	if err != nil {
		return want, err
	}
	id, platform, err := bundle.ImageConfig(ctx, path, inspect)
	if err != nil {
		return want, fmt.Errorf("%w: identify archived image: %w", ErrInvalidManifest, err)
	}
	want.proof = &ImageProof{Config: id, Platform: platform}
	return want, nil
}

// resolve verifies the named image but returns the immutable local ID used for
// creation. A tag moving after this call cannot select another image.
func (w imageExpectation) resolve(ctx context.Context, svc Engine, ref string) (id string, exists bool, err error) {
	svc = unwrapEngine(svc)
	reader, ok := svc.(imageReader)
	if !ok {
		if w.sourceID != "" || w.proof != nil {
			return "", false, errors.New("restore engine must report immutable image identities")
		}
		exists, err := svc.ImageExists(ctx, ref)
		return "", exists, err
	}
	id, err = reader.ImageIdentity(ctx, ref)
	if cerrdefs.IsNotFound(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if id == "" {
		return "", true, errors.New("restore engine returned an empty image ID")
	}
	if w.proof == nil {
		if w.sourceID != "" && id != w.sourceID {
			return id, true, fmt.Errorf("%w: image %s resolves to %s, expected %s", ErrConflict, ref, id, w.sourceID)
		}
		return id, true, nil
	}
	if id == w.proof.Config.String() {
		return id, true, nil
	}
	verifier, ok := svc.(imageConfigVerifier)
	if !ok {
		return id, true, errors.New("restore engine cannot verify a platform image config")
	}
	if err := verifier.VerifyImageConfig(ctx, id, *w.proof); err != nil {
		if errors.Is(err, images.ErrConfigMismatch) {
			return id, true, fmt.Errorf("%w: image %s (%s) does not match archived config %s: %w", ErrConflict, ref, id, w.proof.Config, err)
		}
		return id, true, fmt.Errorf("verify image %s (%s): %w", ref, id, err)
	}
	return id, true, nil
}

type imageLoader interface {
	LoadImageReceipt(context.Context, string, io.Writer) (images.Receipt, error)
}

func loadImage(ctx context.Context, svc Engine, path string, output io.Writer) (images.Receipt, error) {
	if loader, ok := unwrapEngine(svc).(imageLoader); ok {
		return loader.LoadImageReceipt(ctx, path, output)
	}
	return images.Receipt{}, svc.LoadImage(ctx, path, output)
}

// Prefer the configured name. ID-only exports may have no tag at the target,
// in which case an immutable content reference must pass the same exact proof.
func (w imageExpectation) loaded(ctx context.Context, svc Engine, name string, receipt images.Receipt) (string, string, error) {
	id, exists, err := w.resolve(ctx, svc, name)
	if exists || err != nil {
		return id, name, err
	}
	if w.proof != nil {
		refs := []string{receipt.ImageID, w.sourceID, w.proof.Config.String()}
		seen := map[string]bool{name: true}
		for _, ref := range refs {
			if _, err := digest.Parse(ref); err != nil || seen[ref] {
				continue
			}
			seen[ref] = true
			id, exists, err = w.resolve(ctx, svc, ref)
			if err != nil {
				return "", "", err
			}
			if exists {
				return id, ref, nil
			}
		}
	}
	return "", "", fmt.Errorf("archive did not load required image %s", name)
}
