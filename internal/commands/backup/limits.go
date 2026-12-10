package backup

import "github.com/Yui100901/docker-manager/sdk/bundle"

type backupLimits struct{ jsonBytes int64 }

func resolveRestoreLimits(o RestoreOptions) (backupLimits, error) {
	n, e := bundle.JSONLimit(openLimits(o))
	return backupLimits{n}, e
}
