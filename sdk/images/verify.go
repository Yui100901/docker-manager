package images

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	digest "github.com/opencontainers/go-digest"
)

// ErrConfigMismatch identifies a different config, independently of daemon or transport errors.
var ErrConfigMismatch = errors.New("image config mismatch")

// VerifyLoaded checks the exact config imported from the archive. Classic image
// stores report a config digest as the local image ID. Containerd image stores
// report a manifest or index ID; export that immutable ID for the chosen platform
// and verify its referenced config. Layer contents pass through without buffering.
func (e Engine) VerifyLoaded(ctx context.Context, ref string, config digest.Digest, opts ExportOptions) (string, error) {
	if err := opts.limits(); err != nil {
		return "", err
	}
	if err := config.Validate(); err != nil {
		return "", err
	}
	if e.Client == nil {
		return "", errors.New("image engine required")
	}
	info, err := e.Client.ImageInspect(ctx, ref)
	if err != nil {
		return "", err
	}
	if _, err := digest.Parse(info.ID); err != nil {
		return "", fmt.Errorf("invalid Engine image ID: %w", err)
	}
	if info.ID == config.String() {
		return info.ID, nil
	}
	body, err := e.OpenSave(ctx, []string{info.ID}, opts.Platform)
	if err != nil {
		return "", err
	}
	if err := errors.Join(verifySavedConfig(ctx, body, config, opts), body.Close()); err != nil {
		return "", err
	}
	return info.ID, nil
}

func verifySavedConfig(ctx context.Context, body io.Reader, config digest.Digest, opts ExportOptions) error {
	// Either a classic Docker save (expanded layers) or a containerd export
	// (compressed OCI blobs) may be returned by the daemon.
	limit := opts.MaxExpanded + opts.MaxDownload + 2*opts.MaxMetadata + int64(opts.MaxLayers)*4096
	tarReader := tar.NewReader(io.LimitReader(contextReader{ctx, body}, limit))
	classicName := config.Encoded() + ".json"
	ociName := "blobs/" + config.Algorithm().String() + "/" + config.Encoded()
	matched, verified := "", ""
	for {
		h, err := tarReader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		name := strings.TrimPrefix(h.Name, "./")
		if name != "manifest.json" && name != classicName && name != ociName {
			continue
		}
		if h.Size < 0 || h.Size > opts.MaxMetadata || h.Typeflag != tar.TypeReg {
			return errors.New("invalid Engine archive metadata")
		}
		data, err := io.ReadAll(tarReader)
		if err != nil {
			return err
		}
		if name == "manifest.json" {
			var entries []ArchiveManifest
			if err := json.Unmarshal(data, &entries); err != nil {
				return err
			}
			if len(entries) != 1 {
				return errors.New("expected one platform image in Engine archive")
			}
			matched = strings.TrimPrefix(entries[0].Config, "./")
			if matched != classicName && matched != ociName {
				return fmt.Errorf("%w: Engine archive references a different image config", ErrConfigMismatch)
			}
		} else {
			if err := VerifyDigest(data, config, "Engine archive config"); err != nil {
				return err
			}
			verified = name
		}
		if verified != "" && verified == matched {
			return ctx.Err()
		}
	}
	return fmt.Errorf("%w: verified image config not found in Engine archive", ErrConfigMismatch)
}
