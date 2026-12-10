package backup

import "github.com/Yui100901/docker-manager/sdk/bundle"

func validateRestoreJSONBudgetWithLimit(dir string, m BackupManifest, n int64) error {
	return bundle.ValidateJSON(dir, m, n)
}
