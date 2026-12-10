// Package restore plans and applies inspected docker-manager media to one caller-selected Engine.
package restore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/Yui100901/docker-manager/sdk/bundle"
)

type Schedule func(context.Context, int, int, func(context.Context, int) error) error
type scheduleKey struct{}
type Options struct {
	// Schedule optionally controls concurrency and acquisition of caller-owned read budgets during previews.
	Schedule                                        Schedule
	Source, Endpoint, Name                          string
	Replace, NoStart, DryRun, AllowUnsafeHostConfig bool
	ReadyTimeout                                    time.Duration
	Output                                          io.Writer
	Logf                                            func(string, ...any)
	// Record persists an intention before each effect and its observation afterwards.
	// Returning an error stops the operation; use Reconcile on the saved item after reconnecting.
	Record            func(context.Context, Item) error
	op                *operation
	imageExpectations map[string]imageExpectation
}

func (o Options) logf(f string, args ...any) {
	if o.Logf != nil {
		o.Logf(f, args...)
	}
}

type loggingEngine struct {
	Engine
	log func(string, ...any)
}

func recoveryLog(e Engine, f string, args ...any) {
	if l, ok := e.(*loggingEngine); ok {
		l.log(f, args...)
	}
}

type PlanReport = RestorePlanReport
type Prepared struct {
	daemonID string
	archive  *bundle.Archive
	opts     Options
	targets  map[string]string
}

// Preview reads every entry and reports conflicts without modifying Docker.
func Preview(ctx context.Context, e Engine, a *bundle.Archive, o Options) (PlanReport, error) {
	if a == nil || e == nil {
		return PlanReport{}, fmt.Errorf("archive and engine required")
	}
	if err := ctx.Err(); err != nil {
		return PlanReport{}, err
	}
	o.DryRun = true
	if o.Schedule != nil {
		ctx = context.WithValue(ctx, scheduleKey{}, o.Schedule)
	}
	return preview(ctx, e, a.Dir, o.Source, a.Checksum, a.Signature, a.Manifest, o)
}

// AllowMissingChecksums opens historical media for inspection. A caller that has
// independently verified the source can explicitly reopen it with SkipChecksum.
func checkConfirmedMedia(a *bundle.Archive) error {
	if a.Checksum == "missing" {
		return fmt.Errorf("%w: checksums.txt is required for confirmed restore", bundle.ErrChecksum)
	}
	return nil
}

// Prepare validates the whole archive and fixes all target identities before any effect.
func Prepare(ctx context.Context, e Engine, a *bundle.Archive, o Options) (*Prepared, error) {
	if a == nil || e == nil {
		return nil, fmt.Errorf("archive and engine required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	o.DryRun = false
	if err := checkConfirmedMedia(a); err != nil {
		return nil, err
	}
	if len(a.Manifest.Containers) == 0 {
		return nil, fmt.Errorf("manifest does not contain any containers")
	}
	if o.Name != "" && len(a.Manifest.Containers) != 1 {
		return nil, fmt.Errorf("name override requires one container")
	}
	if err := ValidateManifest(a.Dir, a.Manifest, o); err != nil {
		return nil, err
	}
	daemonID, err := e.DaemonID(ctx)
	if err != nil {
		return nil, err
	}
	if daemonID == "" {
		return nil, fmt.Errorf("%w: Docker daemon reported no identity", ErrConflict)
	}
	_, targets, err := InspectTargets(ctx, e, a.Dir, a.Manifest, o)
	if err != nil {
		return nil, err
	}
	if err = ValidateSet(ctx, e, []*bundle.Archive{a}, o); err != nil {
		return nil, err
	}
	return &Prepared{daemonID: daemonID, archive: a, opts: o, targets: targets}, nil
}
func Apply(ctx context.Context, e Engine, p *Prepared) (Receipt, error) {
	if p == nil {
		return Receipt{}, fmt.Errorf("prepared restore required")
	}
	return ApplyReviewed(ctx, e, p.daemonID, p.archive, p.targets, p.opts)
}

// ApplyReviewed executes a plan previously reviewed as part of a multi-archive batch.
// It rechecks the saved target identities. A missing identity entry is rejected.
func ApplyReviewed(ctx context.Context, e Engine, daemonID string, a *bundle.Archive, targets map[string]string, o Options) (Receipt, error) {
	if a == nil || e == nil {
		return Receipt{}, fmt.Errorf("archive and engine required")
	}
	if err := checkConfirmedMedia(a); err != nil {
		return Receipt{}, err
	}
	if err := verifyDaemon(ctx, e, daemonID); err != nil {
		return Receipt{DaemonID: daemonID, Outcome: Pending}, err
	}
	op := &operation{Receipt: Receipt{DaemonID: daemonID, Outcome: Pending}, record: o.Record}
	o.op = op
	o.imageExpectations = make(map[string]imageExpectation)
	o.DryRun = false
	if o.Output == nil {
		o.Output = io.Discard
	}
	if o.Logf != nil {
		e = &loggingEngine{e, o.Logf}
	}
	if len(targets) != len(a.Manifest.Containers) {
		return op.Receipt, fmt.Errorf("reviewed target identities required")
	}
	if err := ValidateManifest(a.Dir, a.Manifest, o); err != nil {
		return op.Receipt, err
	}
	if err := ValidateSet(ctx, e, []*bundle.Archive{a}, o); err != nil {
		return op.Receipt, err
	}
	for _, c := range a.Manifest.Containers {
		if err := ctx.Err(); err != nil {
			return op.Receipt, err
		}
		if err := executeEntry(ctx, e, a.Dir, c, targets, o); err != nil {
			if op.Outcome == Unknown {
				err = errors.Join(ErrUncertain, err)
			}
			return op.Receipt, err
		}
	}
	op.Outcome = Committed
	return op.Receipt, nil
}

const defaultRestoreReadyTimeout = 30 * time.Second
const backupInspectConcurrency = 8

func normalizeContainerName(n string) string { return strings.TrimPrefix(strings.TrimSpace(n), "/") }
func firstContainerName(ns []string) string {
	if len(ns) == 0 {
		return ""
	}
	return normalizeContainerName(ns[0])
}
func isBuiltinNetwork(n string) bool { return n == "" || n == "bridge" || n == "host" || n == "none" }
func isBackupCustomNetwork(n string) bool {
	return !isBuiltinNetwork(n) && n != "default" && !strings.HasPrefix(n, "container:") && !strings.HasPrefix(n, "service:")
}
func forEachErr(ctx context.Context, n, limit int, fn func(context.Context, int) error) error {
	if schedule, ok := ctx.Value(scheduleKey{}).(Schedule); ok {
		return schedule(ctx, n, limit, fn)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var next int
	var mu sync.Mutex
	var wg sync.WaitGroup
	var first error
	for range min(n, limit) {
		wg.Go(func() {
			for {
				mu.Lock()
				i := next
				next++
				mu.Unlock()
				if i >= n || ctx.Err() != nil {
					return
				}
				if err := fn(ctx, i); err != nil {
					mu.Lock()
					if first == nil {
						first = err
					}
					mu.Unlock()
					cancel()
					return
				}
			}
		})
	}
	wg.Wait()
	if first != nil {
		return first
	}
	return ctx.Err()
}
func forEach(ctx context.Context, n, limit int, fn func(context.Context, int)) {
	_ = forEachErr(ctx, n, limit, func(ctx context.Context, i int) error { fn(ctx, i); return nil })
}

func verifyDaemon(ctx context.Context, e Engine, expected string) error {
	if expected == "" {
		return fmt.Errorf("%w: restore has no reviewed Docker daemon identity", ErrConflict)
	}
	actual, err := e.DaemonID(ctx)
	if err != nil {
		return fmt.Errorf("verify Docker daemon: %w", err)
	}
	if expected != actual {
		return fmt.Errorf("%w: selected Docker daemon %q differs from reviewed daemon %q", ErrConflict, actual, expected)
	}
	return nil
}
