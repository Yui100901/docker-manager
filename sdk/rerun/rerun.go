// Package rerun stages and verifies a replacement before retiring the original
// container. The caller selects a single Engine and serializes conflicting
// operations on it. Receipts contain identities, never the full inspect payload.
package rerun

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
)

const OwnerLabel = "com.docker-manager.rerun-owner"

type Engine interface {
	DaemonID(context.Context) (string, error)
	InspectContext(context.Context, string) (container.InspectResponse, error)
	StopContext(context.Context, string) error
	RenameContext(context.Context, string, string) error
	CreateFromInspectContext(context.Context, container.InspectResponse, string) (string, error)
	StartContext(context.Context, string) error
	WaitReadyContext(context.Context, string, bool) error
	RemoveContext(context.Context, string, bool, bool) error
}

type Phase string

const (
	Planned Phase = "planned"
	Stop    Phase = "stop"
	Stage   Phase = "stage"
	Create  Phase = "create"
	Start   Phase = "start"
	Ready   Phase = "ready"
	Switch  Phase = "switch"
	Cleanup Phase = "cleanup"
)

type Outcome string

const (
	Pending    Outcome = "pending"
	Uncertain  Outcome = "unknown"
	RolledBack Outcome = "rolled_back"
	Committed  Outcome = "committed"
)

// Plan can be persisted before any mutation. The caller must associate it with
// the endpoint on which it was generated. The live daemon ID is verified on reuse.
type Plan struct {
	DaemonID       string
	Owner          string
	OriginalID     string
	TargetName     string
	RollbackName   string
	CandidateName  string
	WasRunning     bool
	RequireHealthy bool
	Networks       map[string]string // network name -> network ID observed at preparation
	Volumes        map[string]string // container mount target -> Docker volume name
}
type Receipt struct {
	Plan
	CandidateID string
	Phase       Phase
	Outcome     Outcome
}
type Options struct {
	ReadyTimeout time.Duration
	// Before receives the intended mutation before it is issued. If recording
	// fails, execution stops there; reconcile the previous receipt to recover.
	Before func(context.Context, Receipt) error
	Warnf  func(string, ...any)
}

func (o Options) warnf(format string, args ...any) {
	if o.Warnf != nil {
		o.Warnf(format, args...)
	}
}

func Prepare(ctx context.Context, svc Engine, ref string) (Plan, error) {
	if svc == nil || ref == "" {
		return Plan{}, errors.New("engine and container reference required")
	}
	if err := ctx.Err(); err != nil {
		return Plan{}, err
	}
	daemonID, err := svc.DaemonID(ctx)
	if err != nil {
		return Plan{}, err
	}
	if daemonID == "" {
		return Plan{}, errors.New("Docker daemon has no stable identity")
	}
	info, err := svc.InspectContext(ctx, ref)
	if err != nil {
		return Plan{}, fmt.Errorf("inspect container: %w", err)
	}
	name := normalizeRerunName(info.Name)
	if info.ID == "" || name == "" || info.HostConfig == nil || info.Config == nil || info.State == nil {
		return Plan{}, errors.New("container has no stable identity or complete configuration")
	}
	if info.HostConfig.AutoRemove {
		return Plan{}, fmt.Errorf("cannot safely rerun auto-remove container %s because stopping it would delete the rollback copy", name)
	}
	if info.State.Paused || info.State.Restarting || info.State.Dead || info.State.Status == container.StateRemoving {
		return Plan{}, fmt.Errorf("cannot stage container in state %s", info.State.Status)
	}
	for _, m := range info.Mounts {
		if m.Type == "volume" && (m.Name == "" || m.Destination == "") {
			return Plan{}, errors.New("volume has no stable name or target")
		}
	}
	owner, err := newRerunCandidateOwner()
	if err != nil {
		return Plan{}, err
	}
	prefix := name
	if len(prefix) > 180 {
		prefix = prefix[:180]
	}
	nets, vols := resourceIDs(info)
	return Plan{DaemonID: daemonID, Owner: owner, OriginalID: info.ID, TargetName: name, RollbackName: prefix + "-dm-rerun-rollback-" + owner, CandidateName: prefix + "-dm-rerun-candidate-" + owner, WasRunning: info.State.Running, RequireHealthy: rerunRequiresHealthy(info), Networks: nets, Volumes: vols}, nil
}

func resourceIDs(info container.InspectResponse) (map[string]string, map[string]string) {
	nets := map[string]string{}
	if info.NetworkSettings != nil {
		for name, ep := range info.NetworkSettings.Networks {
			nets[name] = ""
			if ep != nil {
				nets[name] = ep.NetworkID
			}
		}
	}
	vols := map[string]string{}
	for _, m := range info.Mounts {
		if m.Type == "volume" {
			vols[m.Destination] = m.Name
		}
	}
	return nets, vols
}
func (p Plan) matchesCandidate(info container.InspectResponse) bool {
	ns, vs := resourceIDs(info)
	if len(ns) != len(p.Networks) || !maps.Equal(vs, p.Volumes) {
		return false
	}
	for n, id := range p.Networks {
		got, ok := ns[n]
		if !ok || (id != "" && id != got && (got != "" || info.State != nil && info.State.Running)) {
			return false
		}
	}
	return true
}
func (p Plan) valid() bool {
	return p.DaemonID != "" && p.Owner != "" && p.OriginalID != "" && p.TargetName != "" && p.CandidateName != "" && p.RollbackName != "" && p.CandidateName != p.RollbackName && p.TargetName != p.CandidateName && p.TargetName != p.RollbackName
}

// Apply executes a previously prepared plan. A persisted receipt from an
// interrupted attempt must be reconciled before requesting another mutation.
func Apply(ctx context.Context, svc Engine, p Plan, opts Options) (Receipt, error) {
	r := Receipt{Plan: p, Phase: Planned, Outcome: Pending}
	if svc == nil || !p.valid() {
		return r, errors.New("invalid rerun plan")
	}
	if err := ctx.Err(); err != nil {
		return r, err
	}
	if err := p.verifyDaemon(ctx, svc); err != nil {
		return r, err
	}
	info, err := svc.InspectContext(ctx, p.OriginalID)
	if err != nil {
		return r, err
	}
	if info.ID != p.OriginalID || normalizeRerunName(info.Name) != p.TargetName || info.State == nil || info.State.Running != p.WasRunning || info.State.Paused || info.State.Restarting || info.State.Dead || info.HostConfig == nil || info.HostConfig.AutoRemove || info.Config == nil || !p.matchesCandidate(info) {
		return r, errors.New("original identity, state or resources changed since preview")
	}
	mark := func(phase Phase) error {
		r.Phase = phase
		r.Outcome = Uncertain
		if opts.Before != nil {
			return opts.Before(ctx, r)
		}
		return ctx.Err()
	}
	undo := func(cause error) (Receipt, error) {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), rerunRollbackTimeout)
		defer cancel()
		restored, undoErr := Rollback(cleanup, svc, r)
		return restored, errors.Join(cause, undoErr)
	}
	if p.WasRunning {
		if err := mark(Stop); err != nil {
			return r, err
		}
		if err := svc.StopContext(ctx, p.OriginalID); err != nil {
			var recoveryErr error
			if rerunStopResultUncertain(err) {
				recoveryErr = recoverRunningRerunContainer(svc, p.OriginalID, rerunStopRecoveryTimeout(info))
			} else {
				recoveryErr = restoreRunningRerunContainer(svc, p.OriginalID)
			}
			if recoveryErr == nil {
				r.Outcome = RolledBack
			}
			return r, errors.Join(fmt.Errorf("stop existing container %s: %w", p.TargetName, err), recoveryErr)
		}
	}
	if err := ctx.Err(); err != nil {
		return undo(err)
	}
	if err := mark(Stage); err != nil {
		return r, err
	}
	if err := svc.RenameContext(ctx, p.OriginalID, p.RollbackName); err != nil {
		current, readErr := inspectRerunContainerForCleanup(svc, p.OriginalID)
		if readErr != nil || current.ID != p.OriginalID || normalizeRerunName(current.Name) != p.RollbackName {
			return undo(errors.Join(fmt.Errorf("stage existing container %s: %w", p.TargetName, err), readErr))
		}
		opts.warnf("rerun staging rename returned an error but was committed: container=%s error=%v", p.TargetName, err)
	}

	if err := mark(Create); err != nil {
		return r, err
	}
	r.CandidateID, err = svc.CreateFromInspectContext(ctx, withRerunCandidateOwner(info, p.Owner), p.CandidateName)
	if err != nil {
		return undo(fmt.Errorf("create rerun candidate %s: %w", p.TargetName, err))
	}
	ref := r.CandidateID
	if ref == "" {
		ref = p.CandidateName
	}
	candidate, err := svc.InspectContext(ctx, ref)
	if err != nil {
		return undo(err)
	}
	if !r.owns(candidate) || normalizeRerunName(candidate.Name) != p.CandidateName {
		return undo(errors.New("candidate identity or ownership label mismatch"))
	}
	r.CandidateID = candidate.ID
	if !p.matchesCandidate(candidate) {
		return undo(errors.New("candidate volumes or networks do not match original"))
	}
	if p.WasRunning {
		if err := mark(Start); err != nil {
			return r, err
		}
		if err := svc.StartContext(ctx, r.CandidateID); err != nil {
			return undo(fmt.Errorf("start rerun candidate %s: %w", p.TargetName, err))
		}
		if err := mark(Ready); err != nil {
			return r, err
		}
		timeout := opts.ReadyTimeout
		if timeout <= 0 {
			timeout = 30 * time.Second
		}
		readyCtx, cancel := context.WithTimeout(ctx, timeout)
		err := svc.WaitReadyContext(readyCtx, r.CandidateID, p.RequireHealthy)
		cancel()
		if err != nil {
			return undo(fmt.Errorf("rerun candidate %s did not become ready: %w", p.TargetName, err))
		}
	}
	if err := ctx.Err(); err != nil {
		return undo(err)
	}
	if err := mark(Switch); err != nil {
		return r, err
	}
	if err := svc.RenameContext(ctx, r.CandidateID, p.TargetName); err != nil {
		current, readErr := inspectRerunContainerForCleanup(svc, r.CandidateID)
		if readErr != nil || !r.owns(current) || normalizeRerunName(current.Name) != p.TargetName {
			return undo(errors.Join(fmt.Errorf("commit rerun candidate %s: %w", p.TargetName, err), readErr))
		}
		opts.warnf("rerun candidate rename returned an error but was committed: container=%s error=%v", p.TargetName, err)
	}
	if err := mark(Cleanup); err != nil {
		return r, err
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), rerunRollbackTimeout)
	defer cancel()
	return Finish(cleanup, svc, r, opts.Warnf)
}

// Finish verifies the live published candidate, old ID and rollback name before
// retiring the old container without its volumes. A verified lost deletion
// acknowledgement succeeds without issuing another removal.
func Finish(ctx context.Context, svc Engine, r Receipt, warnf func(string, ...any)) (Receipt, error) {
	if r.Phase != Cleanup || r.CandidateID == "" {
		return r, errors.New("no confirmed candidate switch to finish")
	}
	obs, err := Reconcile(ctx, svc, r)
	if err != nil {
		return r, err
	}
	if obs.Outcome == Committed {
		r.Outcome = Committed
		r.CandidateID = obs.CandidateID
		return r, nil
	}
	if obs.CandidateName != r.TargetName || obs.CandidateID != r.CandidateID || !obs.CandidateReady || obs.OriginalName != r.RollbackName || obs.OriginalRunning {
		return r, errors.New("staged original or replacement changed before retiring original")
	}
	if err := svc.RemoveContext(ctx, r.OriginalID, false, false); err != nil {
		_, verify := svc.InspectContext(ctx, r.OriginalID)
		if !cerrdefs.IsNotFound(verify) {
			return r, fmt.Errorf("remove rerun rollback container %s (%s): %w; healthy new container retained as %s", r.TargetName, r.RollbackName, errors.Join(err, verify), r.TargetName)
		}
		if warnf != nil {
			warnf("rerun old-container removal returned an error but the rollback copy is gone: container=%s error=%v", r.TargetName, err)
		}
	}
	r.Outcome = Committed
	return r, nil
}
func (r Receipt) owns(c container.InspectResponse) bool {
	return c.ID != "" && c.ID != r.OriginalID && (r.CandidateID == "" || r.CandidateID == c.ID) && c.Config != nil && r.Owner != "" && c.Config.Labels[OwnerLabel] == r.Owner
}

func (p Plan) verifyDaemon(ctx context.Context, e Engine) error {
	actual, err := e.DaemonID(ctx)
	if err != nil {
		return fmt.Errorf("verify Docker daemon: %w", err)
	}
	if p.DaemonID == "" || p.DaemonID != actual {
		return fmt.Errorf("rerun receipt belongs to Docker daemon %q, found %q", p.DaemonID, actual)
	}
	return nil
}
