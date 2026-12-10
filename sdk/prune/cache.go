package prune

import (
	"fmt"
	"time"

	"github.com/moby/moby/api/types/build"
)

type CacheIdentity struct {
	ID             string
	UntilCutoff    time.Time
	HasUntilCutoff bool
}

func SnapshotCache(cache *build.CacheRecord, cutoff time.Time, hasCutoff bool) *CacheIdentity {
	if cache == nil {
		return nil
	}
	return &CacheIdentity{
		ID:             cache.ID,
		UntilCutoff:    cutoff,
		HasUntilCutoff: hasCutoff,
	}
}

func (Snapshot *CacheIdentity) validateCurrent(cache *build.CacheRecord) error {
	if Snapshot == nil {
		return fmt.Errorf("%w: snapshot identity is missing", ErrRefused)
	}
	if cache == nil || cache.ID != Snapshot.ID {
		return fmt.Errorf("%w: cache identity changed after the report snapshot", ErrRefused)
	}
	if cache.InUse {
		return fmt.Errorf("%w: cache record is now in use", ErrRefused)
	}
	if Snapshot.HasUntilCutoff && cache.LastUsedAt != nil && cache.LastUsedAt.After(Snapshot.UntilCutoff) {
		return fmt.Errorf("%w: cache record was used after the fixed until cutoff %s", ErrRefused, Snapshot.UntilCutoff.Format(time.RFC3339Nano))
	}
	return nil
}
