package docker

import (
	"context"
	"fmt"
	"io"
	"os"

	shared "github.com/Yui100901/docker-manager/sdk/images"
	"github.com/moby/moby/api/pkg/authconfig"
	"github.com/moby/moby/api/types/image"
	"github.com/moby/moby/api/types/registry"
	"github.com/moby/moby/client"
)

type ImageManager struct {
	cli *client.Client
}

type readOnlyReader = shared.ReaderOnly

// EncodeRegistryAuth serializes Docker registry credentials for X-Registry-Auth.
func EncodeRegistryAuth(config registry.AuthConfig) (string, error) {
	return authconfig.Encode(config)
}

func NewImageManager() (*ImageManager, error) {
	cli, err := initMobyClient()
	if err != nil {
		return nil, err
	}
	return &ImageManager{cli: cli}, nil
}

func (im *ImageManager) List(all bool) ([]image.Summary, error) {
	return im.ListWithContext(context.Background(), all)
}

func (im *ImageManager) ListWithContext(ctx context.Context, all bool) ([]image.Summary, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	result, err := im.cli.ImageList(ctx, client.ImageListOptions{All: all})
	if err != nil {
		return nil, err
	}
	return result.Items, nil
}

func (im *ImageManager) Save(images []string, outputFile string) error {
	return im.SaveWithContext(context.Background(), images, outputFile)
}

func (im *ImageManager) SaveWithContext(ctx context.Context, images []string, outputFile string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	reader, err := (shared.Engine{Client: im.cli}).OpenSave(ctx, images)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := reader.Close(); cerr != nil {
			_, _ = fmt.Fprintf(os.Stderr, "warning: close image save reader failed: %v\n", cerr)
		}
	}()

	file, err := os.Create(outputFile)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := file.Close(); cerr != nil {
			_, _ = fmt.Fprintf(os.Stderr, "warning: close file %s failed: %v\n", outputFile, cerr)
		}
	}()

	_, err = shared.Copy(ctx, file, reader)
	return err
}

func (im *ImageManager) Load(inputFile string) error {
	return im.LoadWithContext(context.Background(), inputFile, os.Stdout)
}

func (im *ImageManager) LoadWithContext(ctx context.Context, inputFile string, output io.Writer) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if output == nil {
		output = io.Discard
	}
	file, err := os.Open(inputFile)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := file.Close(); cerr != nil {
			_, _ = fmt.Fprintf(os.Stderr, "warning: close file %s failed: %v\n", inputFile, cerr)
		}
	}()

	_, err = (shared.Engine{Client: im.cli}).Load(ctx, file, output)
	return err
}

func (im *ImageManager) Tag(ctx context.Context, source, target string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	_, err := im.cli.ImageTag(ctx, client.ImageTagOptions{Source: source, Target: target})
	return err
}

func (im *ImageManager) Push(ctx context.Context, ref string) error {
	return im.PushWithOutput(ctx, ref, os.Stdout)
}

func (im *ImageManager) PushWithOutput(ctx context.Context, ref string, output io.Writer) error {
	return im.PushWithAuthOutput(ctx, ref, "", output)
}

func (im *ImageManager) PushWithAuthOutput(ctx context.Context, ref, registryAuth string, output io.Writer) error {
	if ctx == nil {
		ctx = context.Background()
	}
	_, err := (shared.Engine{Client: im.cli}).Push(ctx, ref, registryAuth, output)
	return err
}

func copyDockerPushStream(ctx context.Context, dst io.Writer, src io.Reader) error {
	_, err := shared.ConsumeProgress(ctx, "push", dst, src)
	return err
}
