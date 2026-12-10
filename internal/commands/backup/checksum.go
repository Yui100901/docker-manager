package backup

import (
	"context"

	"github.com/Yui100901/docker-manager/sdk/bundle"
)

func writeChecksumsWithContext(ctx context.Context, dir string) error {
	return bundle.WriteChecksums(ctx, dir)
}
func verifyBackupChecksumsWithContext(ctx context.Context, dir string) (bool, error) {
	return bundle.VerifyChecksums(ctx, dir)
}
