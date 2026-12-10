package backup

import (
	"log"

	"docker-manager/internal/docker"
	"docker-manager/internal/parallel"

	"github.com/Yui100901/docker-manager/sdk/restore"
)

func (o RestoreOptions) sdk(source string) restore.Options {
	return restore.Options{Schedule: parallel.ForEachIndexErr, Name: o.Name, Replace: o.Replace, NoStart: o.NoStart, DryRun: o.DryRun, AllowUnsafeHostConfig: o.AllowUnsafeHostConfig, ReadyTimeout: o.ReadyTimeout, Output: o.Output, Source: source, Endpoint: docker.Endpoint(), Logf: log.Printf}
}
