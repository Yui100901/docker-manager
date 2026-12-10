package backup

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/Yui100901/docker-manager/sdk/images"
	"github.com/Yui100901/docker-manager/sdk/restore"
	mobyclient "github.com/moby/moby/client"
)

func backupCopyWithContext(ctx context.Context, dst io.Writer, src io.Reader) error {
	if ctx == nil {
		ctx = context.Background()
	}
	_, err := images.Copy(ctx, dst, src)
	return err
}

func (s *dockerBackupService) SaveImage(ctx context.Context, refs []string, outputFile string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	// Publish only a complete Engine stream. A failed export leaves an existing
	// file untouched, including when the source reference disappears mid-read.
	f, err := os.CreateTemp(filepath.Dir(outputFile), ".dm-image-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = (images.Engine{Client: s.cli}).Save(ctx, f, refs)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), outputFile)
}

type dockerBackupService struct {
	*restore.MobyEngine
	cli *mobyclient.Client
}
