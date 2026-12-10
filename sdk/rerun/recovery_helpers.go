package rerun

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
)

const (
	rerunRollbackTimeout     = 30 * time.Second
	rerunStatePollInterval   = 100 * time.Millisecond
	rerunStopRecoveryMax     = 2 * time.Minute
	rerunStopRecoveryMargin  = 5 * time.Second
	rerunFinalInspectTimeout = 5 * time.Second
)

func removeRerunContainerForRollback(ctx context.Context, svc Engine, candidateRef, candidateOwner string) error {
	id, exists, ownershipErr := inspectOwnedRerunCandidate(ctx, svc, candidateRef, candidateOwner)
	if ownershipErr != nil {
		return fmt.Errorf("verify rerun candidate ownership before rollback: %w", ownershipErr)
	}
	if !exists {
		return nil
	}
	err := svc.RemoveContext(ctx, id, true, false)
	if err == nil || cerrdefs.IsNotFound(err) {
		return nil
	}
	_, inspectErr := svc.InspectContext(ctx, id)
	if cerrdefs.IsNotFound(inspectErr) {
		return nil
	}
	if inspectErr != nil {
		return errors.Join(fmt.Errorf("remove rerun candidate %s: %w", id, err), fmt.Errorf("verify rerun candidate removal %s: %w", id, inspectErr))
	}
	return fmt.Errorf("remove rerun candidate %s: %w; candidate still exists after verification", id, err)
}

func inspectOwnedRerunCandidate(ctx context.Context, svc Engine, candidateRef, candidateOwner string) (string, bool, error) {
	if candidateOwner == "" {
		return "", false, errors.New("rerun candidate ownership marker is empty; refusing cleanup")
	}
	actual, err := svc.InspectContext(ctx, candidateRef)
	if err != nil {
		if cerrdefs.IsNotFound(err) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("inspect rerun candidate %s: %w", candidateRef, err)
	}

	if actual.Config == nil || actual.Config.Labels[OwnerLabel] != candidateOwner {
		return "", true, fmt.Errorf("container %s does not carry this rerun transaction's ownership label; refusing cleanup", candidateRef)
	}
	if actual.ID == "" {
		return "", true, fmt.Errorf("owned rerun candidate %s has no stable container ID; refusing cleanup", candidateRef)
	}
	return actual.ID, true, nil
}

func withRerunCandidateOwner(inspect container.InspectResponse, owner string) container.InspectResponse {
	config := &container.Config{}
	if inspect.Config != nil {
		*config = *inspect.Config
	}
	config.Labels = make(map[string]string, len(config.Labels)+1)
	if inspect.Config != nil {
		for key, value := range inspect.Config.Labels {
			config.Labels[key] = value
		}
	}
	config.Labels[OwnerLabel] = owner
	inspect.Config = config
	return inspect
}

func newRerunCandidateOwner() (string, error) {
	random := make([]byte, 16)
	if _, err := rand.Read(random); err != nil {
		return "", fmt.Errorf("generate rerun candidate ownership marker: %w", err)
	}
	return hex.EncodeToString(random), nil
}

func inspectRerunContainerForCleanup(svc Engine, id string) (container.InspectResponse, error) {
	cleanupCtx, cancel := context.WithTimeout(context.Background(), rerunRollbackTimeout)
	defer cancel()
	return svc.InspectContext(cleanupCtx, id)
}

func rerunStopRecoveryTimeout(inspect container.InspectResponse) time.Duration {
	timeout := rerunRollbackTimeout
	if inspect.Config == nil || inspect.Config.StopTimeout == nil || *inspect.Config.StopTimeout <= 0 {
		return timeout
	}
	candidate := time.Duration(*inspect.Config.StopTimeout)*time.Second + rerunStopRecoveryMargin
	if candidate > timeout {
		timeout = candidate
	}
	if timeout > rerunStopRecoveryMax {
		return rerunStopRecoveryMax
	}
	return timeout
}

func rerunStopResultUncertain(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var networkErr net.Error
	return errors.As(err, &networkErr)
}

func recoverRunningRerunContainer(svc Engine, id string, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = rerunRollbackTimeout
	}
	cleanupCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	ticker := time.NewTicker(rerunStatePollInterval)
	defer ticker.Stop()

	sawStopped := false
	var lastErr error
	for {
		current, err := svc.InspectContext(cleanupCtx, id)
		if err != nil {
			lastErr = fmt.Errorf("inspect original rerun container %s while reconciling stop: %w", id, err)
		} else if current.ID != id {
			return errors.New("original ID changed during stop recovery")
		} else if current.State != nil && current.State.Running {
			if sawStopped {
				return nil
			}
			lastErr = nil
		} else {
			sawStopped = true
			if startErr := svc.StartContext(cleanupCtx, id); startErr != nil {
				lastErr = fmt.Errorf("restart original rerun container %s after uncertain stop: %w", id, startErr)
			} else {
				lastErr = nil
			}
		}

		select {
		case <-cleanupCtx.Done():
			verifyCtx, verifyCancel := context.WithTimeout(context.Background(), rerunFinalInspectTimeout)
			current, inspectErr := svc.InspectContext(verifyCtx, id)
			verifyCancel()
			if inspectErr == nil && current.ID == id && current.State != nil && current.State.Running {
				return nil
			}
			return errors.Join(lastErr, inspectErr, fmt.Errorf("restore original container %s to running state: %w", id, cleanupCtx.Err()))
		case <-ticker.C:
		}
	}
}

func restoreRunningRerunContainer(svc Engine, id string) error {
	cleanupCtx, cancel := context.WithTimeout(context.Background(), rerunRollbackTimeout)
	defer cancel()
	current, err := svc.InspectContext(cleanupCtx, id)
	if err != nil {
		return fmt.Errorf("inspect original rerun container %s after stop error: %w", id, err)
	}
	if current.ID != id {
		return errors.New("original ID changed during stop recovery")
	}
	if current.State != nil && current.State.Running {
		return nil
	}
	startErr := svc.StartContext(cleanupCtx, id)
	rechecked, inspectErr := svc.InspectContext(cleanupCtx, id)
	if inspectErr == nil && rechecked.ID == id && rechecked.State != nil && rechecked.State.Running {
		return nil
	}
	if startErr == nil {
		startErr = errors.New("start returned successfully but the container is not running")
	}
	return errors.Join(fmt.Errorf("restart original rerun container %s after stop error: %w", id, startErr), inspectErr)
}

func rerunRequiresHealthy(inspect container.InspectResponse) bool {
	return inspect.Config != nil && inspect.Config.Healthcheck != nil && len(inspect.Config.Healthcheck.Test) > 0 &&
		!strings.EqualFold(strings.TrimSpace(inspect.Config.Healthcheck.Test[0]), "NONE")
}

func normalizeRerunName(name string) string {
	return strings.TrimPrefix(strings.TrimSpace(name), "/")
}
