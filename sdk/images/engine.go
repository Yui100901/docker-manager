// Package images streams image archives and registry transfers for a caller-selected Engine.
package images

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/moby/moby/api/pkg/authconfig"
	"github.com/moby/moby/api/types/registry"
	"github.com/moby/moby/client"
	digest "github.com/opencontainers/go-digest"
	oci "github.com/opencontainers/image-spec/specs-go/v1"
)

type Engine struct{ Client *client.Client }

// OpenSave opens the archive before a caller creates or truncates its output file.
func (e Engine) OpenSave(ctx context.Context, refs []string, platforms ...oci.Platform) (io.ReadCloser, error) {
	if e.Client == nil {
		return nil, errors.New("image engine required")
	}
	if len(refs) == 0 {
		return nil, errors.New("missing image references")
	}
	var opts []client.ImageSaveOption
	if len(platforms) > 0 {
		opts = append(opts, client.ImageSaveWithPlatforms(platforms...))
	}
	return e.Client.ImageSave(ctx, refs, opts...)
}

func (e Engine) Save(ctx context.Context, dst io.Writer, refs []string, platforms ...oci.Platform) error {
	if dst == nil {
		return errors.New("image archive destination required")
	}
	body, err := e.OpenSave(ctx, refs, platforms...)
	if err != nil {
		return err
	}
	_, err = Copy(ctx, dst, body)
	return errors.Join(err, body.Close())
}

// ReaderOnly leaves ownership of the input stream with the caller.
type ReaderOnly struct{ io.Reader }

func (e Engine) Load(ctx context.Context, src io.Reader, output io.Writer, platforms ...oci.Platform) (Receipt, error) {
	if e.Client == nil || src == nil {
		return Receipt{}, errors.New("image engine and archive required")
	}
	opts := []client.ImageLoadOption{client.ImageLoadWithQuiet(false)}
	if len(platforms) > 0 {
		opts = append(opts, client.ImageLoadWithPlatforms(platforms...))
	}
	body, err := e.Client.ImageLoad(ctx, ReaderOnly{src}, opts...)
	if err != nil {
		return Receipt{}, err
	}
	result, err := ConsumeProgress(ctx, "load", output, body)
	return result, errors.Join(err, body.Close())
}

func (e Engine) Pull(ctx context.Context, ref, registryAuth string, output io.Writer, platforms ...oci.Platform) (Receipt, error) {
	if e.Client == nil {
		return Receipt{}, errors.New("image engine required")
	}
	body, err := e.Client.ImagePull(ctx, ref, client.ImagePullOptions{RegistryAuth: registryAuth, Platforms: platforms})
	if err != nil {
		return Receipt{}, err
	}
	receipt, err := ConsumeProgress(ctx, "pull", output, body)
	if err = errors.Join(err, body.Close()); err != nil {
		return receipt, err
	}
	if len(platforms) > 0 {
		for _, p := range platforms {
			info, err := e.Client.ImageInspect(ctx, ref, client.ImageInspectWithPlatform(&p))
			if err != nil {
				return receipt, err
			}
			receipt.PlatformImages = append(receipt.PlatformImages, PlatformImage{p, info.ID})
		}
		if len(receipt.PlatformImages) == 1 {
			receipt.ImageID = receipt.PlatformImages[0].ImageID
		}
		return receipt, nil
	}
	info, err := e.Client.ImageInspect(ctx, ref)
	if err == nil {
		receipt.ImageID = info.ID
	}
	return receipt, err
}

func (e Engine) Push(ctx context.Context, ref, registryAuth string, output io.Writer) (Receipt, error) {
	if e.Client == nil {
		return Receipt{}, errors.New("image engine required")
	}
	if registryAuth == "" {
		var err error
		registryAuth, err = authconfig.Encode(registry.AuthConfig{})
		if err != nil {
			return Receipt{}, err
		}
	}
	body, err := e.Client.ImagePush(ctx, ref, client.ImagePushOptions{RegistryAuth: registryAuth})
	if err != nil {
		return Receipt{}, err
	}
	receipt, err := ConsumeProgress(ctx, "push", output, body)
	return receipt, errors.Join(err, body.Close())
}

type PlatformImage struct {
	Platform oci.Platform
	ImageID  string
}

type Receipt struct {
	PlatformImages []PlatformImage
	ImageID        string
	ManifestDigest digest.Digest
	Loaded         []string
}

// ConsumeProgress preserves CLI output while checking asynchronous Engine error records.
// Older daemons also emit plain text status on load.
func ConsumeProgress(ctx context.Context, operation string, dst io.Writer, src io.Reader) (Receipt, error) {
	if dst == nil {
		dst = io.Discard
	}
	var receipt Receipt
	scanner := bufio.NewScanner(src)
	scanner.Buffer(make([]byte, 32<<10), 4<<20)
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return receipt, err
		}
		line := scanner.Text()
		if _, err := io.WriteString(dst, line+"\n"); err != nil {
			return receipt, err
		}
		if strings.TrimSpace(line) == "" {
			continue
		}
		var m struct {
			Error       string
			ErrorDetail *struct {
				Message string
				Code    int
			}
			Aux struct {
				Digest digest.Digest
				ID     string
			}
			Status, Stream string
		}
		if err := json.Unmarshal(scanner.Bytes(), &m); err != nil {
			if !strings.HasPrefix(strings.TrimSpace(line), "{") {
				continue
			}
			return receipt, fmt.Errorf("docker %s progress: %w", operation, err)
		}
		if m.ErrorDetail != nil {
			if m.ErrorDetail.Message != "" {
				m.Error = m.ErrorDetail.Message
			}
			if m.ErrorDetail.Code != 0 && m.Error == "" {
				m.Error = fmt.Sprintf("Engine error code %d", m.ErrorDetail.Code)
			}
		}
		if m.Error != "" {
			return receipt, fmt.Errorf("docker %s failed: %s", operation, m.Error)
		}
		if m.Aux.Digest != "" {
			if err := m.Aux.Digest.Validate(); err != nil {
				return receipt, err
			}
			receipt.ManifestDigest = m.Aux.Digest
		}
		if receipt.ManifestDigest == "" {
			_, summary, ok := strings.Cut(m.Status, "digest: ")
			if ok {
				fields := strings.Fields(summary)
				if len(fields) > 0 {
					if id, err := digest.Parse(fields[0]); err == nil {
						receipt.ManifestDigest = id
					}
				}
			}
		}
		if m.Aux.ID != "" {
			receipt.ImageID = m.Aux.ID
		}
		if v, ok := strings.CutPrefix(strings.TrimSpace(m.Stream), "Loaded image: "); ok {
			if len(receipt.Loaded) >= 4096 {
				return receipt, errors.New("too many loaded image references")
			}
			receipt.Loaded = append(receipt.Loaded, v)
		}
		if v, ok := strings.CutPrefix(strings.TrimSpace(m.Stream), "Loaded image ID: "); ok {
			receipt.ImageID = v
		}
	}
	return receipt, errors.Join(scanner.Err(), ctx.Err())
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

func Copy(ctx context.Context, dst io.Writer, src io.Reader) (int64, error) {
	return io.Copy(dst, contextReader{ctx, src})
}
