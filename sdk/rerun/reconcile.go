package rerun

import (
	"context"
	"errors"
	"fmt"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
)

// Observation describes only verified state on the selected daemon. An error
// means the caller cannot infer absence or safely retry from this observation.
type Observation struct {
	OriginalName    string
	OriginalRunning bool
	CandidateID     string
	CandidateName   string
	CandidateReady  bool
	Outcome         Outcome
}

func inspectMaybe(ctx context.Context, svc Engine, ref string) (container.InspectResponse, bool, error) {
	c, err := svc.InspectContext(ctx, ref)
	if cerrdefs.IsNotFound(err) {
		return container.InspectResponse{}, false, nil
	}
	if err != nil {
		return c, false, err
	}
	if c.ID == "" || normalizeRerunName(c.Name) == "" {
		return c, false, errors.New("inspection returned no stable identity")
	}
	return c, true, nil
}

// Reconcile checks saved IDs, names and labels without mutation. It is safe to
// repeat even after losing the reply to the final container removal.
func Reconcile(ctx context.Context, svc Engine, r Receipt) (Observation, error) {
	obs := Observation{Outcome: Uncertain}
	if svc == nil || !r.Plan.valid() {
		return obs, errors.New("invalid rerun receipt")
	}
	if err := ctx.Err(); err != nil {
		return obs, err
	}
	if err := r.verifyDaemon(ctx, svc); err != nil {
		return obs, err
	}
	old, exists, err := inspectMaybe(ctx, svc, r.OriginalID)
	if err != nil {
		return obs, err
	}
	if exists {
		obs.OriginalName = normalizeRerunName(old.Name)
		if old.ID != r.OriginalID || (obs.OriginalName != r.TargetName && obs.OriginalName != r.RollbackName) || old.State == nil {
			return obs, errors.New("original identity or state changed")
		}
		obs.OriginalRunning = old.State.Running
	}
	ref := r.CandidateID
	if ref == "" {
		ref = r.CandidateName
	}
	current, found, err := inspectMaybe(ctx, svc, ref)
	if err != nil {
		return obs, err
	}
	if !found {
		current, found, err = inspectMaybe(ctx, svc, r.TargetName)
		if err != nil {
			return obs, err
		}
		if found && current.ID == r.OriginalID {
			found = false
		}
	}
	if found {
		if !r.owns(current) {
			return obs, fmt.Errorf("container %s does not carry this rerun transaction's ownership label or ID", ref)
		}
		obs.CandidateName = normalizeRerunName(current.Name)
		if obs.CandidateName != r.CandidateName && obs.CandidateName != r.TargetName {
			return obs, errors.New("candidate has an unexpected name")
		}
		obs.CandidateID = current.ID
		obs.CandidateReady = current.State != nil && current.State.Running == r.WasRunning && r.matchesCandidate(current) && (!r.WasRunning || !r.RequireHealthy || current.State.Health != nil && current.State.Health.Status == container.Healthy)
	}
	switch {
	case !exists && obs.CandidateName == r.TargetName && obs.CandidateID != "" && obs.CandidateReady:
		obs.Outcome = Committed
	case exists && obs.OriginalName == r.TargetName && obs.OriginalRunning == r.WasRunning && obs.CandidateID == "":
		obs.Outcome = RolledBack
	}
	return obs, nil
}

// Rollback uses only IDs anchored in the receipt or verified through its
// unique operation label. If the old ID has already been removed it never
// removes the published candidate.
func Rollback(ctx context.Context, svc Engine, r Receipt) (Receipt, error) {
	if svc == nil || !r.Plan.valid() {
		return r, errors.New("invalid rerun receipt")
	}
	if r.Outcome == Committed {
		return r, errors.New("original already retired; rollback is unavailable")
	}
	r.Outcome = Uncertain
	if err := r.verifyDaemon(ctx, svc); err != nil {
		return r, err
	}
	old, exists, err := inspectMaybe(ctx, svc, r.OriginalID)
	if err != nil {
		return r, err
	}
	if !exists {
		obs, readErr := Reconcile(ctx, svc, r)
		if readErr == nil && obs.Outcome == Committed {
			r.Outcome = Committed
			r.CandidateID = obs.CandidateID
		}
		return r, errors.Join(errors.New("original container no longer exists; preserving replacement"), readErr)
	}
	oldName := normalizeRerunName(old.Name)
	if old.ID != r.OriginalID || (oldName != r.TargetName && oldName != r.RollbackName) {
		return r, errors.New("original identity or rollback name changed")
	}
	target, taken, err := inspectMaybe(ctx, svc, r.TargetName)
	if err != nil {
		return r, err
	}
	if taken && target.ID != r.OriginalID && !r.owns(target) {
		return r, errors.New("target name belongs to another container")
	}
	ref := r.CandidateID
	if ref == "" {
		ref = r.CandidateName
	}
	if taken && r.owns(target) {
		ref = target.ID
	}
	var cleanupErr error
	candidate, found, err := inspectMaybe(ctx, svc, ref)
	if err != nil {
		return r, err
	}
	if found {
		if !r.owns(candidate) {
			cleanupErr = errors.New("candidate ownership label or ID mismatch; refusing cleanup")
		} else {
			r.CandidateID = candidate.ID
			if name := normalizeRerunName(candidate.Name); name != r.CandidateName && name != r.TargetName {
				return r, errors.New("candidate has unexpected name; refusing cleanup")
			}
			if err := removeRerunContainerForRollback(ctx, svc, candidate.ID, r.Owner); err != nil {
				return r, err
			}
		}
	}
	if oldName != r.TargetName {
		if err := svc.RenameContext(ctx, r.OriginalID, r.TargetName); err != nil {
			current, readErr := svc.InspectContext(ctx, r.OriginalID)
			if readErr != nil || current.ID != r.OriginalID || normalizeRerunName(current.Name) != r.TargetName {
				return r, errors.Join(err, readErr, cleanupErr)
			}
		}
	}
	if old.State == nil {
		return r, errors.New("original runtime state is unavailable")
	}
	if old.State.Running != r.WasRunning {
		if !r.WasRunning {
			return r, errors.New("original container was externally started; refusing to stop it")
		}
		if err := svc.StartContext(ctx, r.OriginalID); err != nil {
			current, readErr := svc.InspectContext(ctx, r.OriginalID)
			if readErr != nil || current.ID != r.OriginalID || current.State == nil || !current.State.Running {
				return r, errors.Join(err, readErr, cleanupErr)
			}
		}
	}
	if cleanupErr == nil {
		r.Outcome = RolledBack
	}
	return r, cleanupErr
}
