package diagnostics

import (
	"docker-manager/internal/docker"
	"github.com/Yui100901/docker-manager/sdk/prune"
	mobyclient "github.com/moby/moby/client"
	"time"
)

type pruneDockerService = prune.Client

var newPruneDockerService = func() (pruneDockerService, error) {
	client, err := docker.NewMobyClient()
	if err != nil {
		return nil, err
	}
	return prune.NewClient(client), nil
}

func pruneBuildCacheOptions(id string, t time.Time, has bool) mobyclient.BuildCachePruneOptions {
	return prune.CacheOptions(id, t, has)
}
func pruneBuildCacheUntilDuration(t, now time.Time) string { return prune.CacheAge(t, now) }
