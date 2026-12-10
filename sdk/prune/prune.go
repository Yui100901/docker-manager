// Package prune previews and rechecks exact resource IDs on one caller-selected Engine.
package prune

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
)

type Key struct {
	Kind string
	ID   string
}

var ErrRefused = errors.New("resource deletion refused")

// Protection returns a reason when a project, deployment, or operator still owns the resource.
// An error means ownership could not be verified; that item is skipped.
type Protection func(context.Context, Key) (reason string, err error)

type ReferenceReader func(context.Context, Client) (map[string][]string, []string, error)

type ApplyOptions struct {
	AllowNonAtomic   bool
	Protected        Protection
	VolumeReferences ReferenceReader
}

// Preview collects disk use and includes references from stopped containers.
func Preview(ctx context.Context, client Client, endpoint string, filter FilterOptions) (Plan, error) {
	scope, err := NewScope(filter)
	if err != nil {
		return Plan{}, err
	}
	return PreviewScope(ctx, client, endpoint, scope, nil, nil)
}

// PreviewScope lets a caller enforce an item budget and provide volume reference checks.
func PreviewScope(ctx context.Context, client Client, endpoint string, scope Scope, check func(context.Context, Scope, DiskUsage) error, reader ReferenceReader) (Plan, error) {
	usage, err := client.DiskUsage(ctx, UsageOptions(scope))
	if err != nil {
		return Plan{}, err
	}
	if check != nil {
		if err := check(ctx, scope, usage); err != nil {
			return Plan{}, err
		}
	}
	if err := ctx.Err(); err != nil {
		return Plan{}, err
	}
	var refs map[string][]string
	var warnings []string
	if scope.Includes(pruneKindVolume) && len(usage.Volumes) > 0 {
		refs, warnings, err = references(ctx, client, reader)
		if err != nil {
			return Plan{}, err
		}
	}
	plan, err := BuildPlan(ctx, endpoint, usage, scope, refs, warnings)
	plan.origin, _ = client.(*dockerPruneService)
	if err == nil && plan.origin != nil {
		plan.seal, err = plan.fingerprint()
	}
	return plan, err
}

func (p Plan) fingerprint() (string, error) {
	// Include identities omitted from the CLI JSON report, particularly same-name volumes.
	h := sha256.New()
	enc := json.NewEncoder(h)
	if err := enc.Encode(p); err != nil {
		return "", err
	}
	for _, v := range p.UnusedVolumes {
		if err := enc.Encode(v.Snapshot); err != nil {
			return "", err
		}
	}
	for _, v := range p.BuildCaches {
		if err := enc.Encode(v.Snapshot); err != nil {
			return "", err
		}
	}
	return string(h.Sum(nil)), nil
}

func (p Plan) checkSeal() error {
	signature, err := p.fingerprint()
	if err != nil || p.seal == "" || signature != p.seal {
		return fmt.Errorf("%w: preview has changed; create a fresh preview", ErrRefused)
	}
	return nil
}

func references(ctx context.Context, client Client, custom ReferenceReader) (map[string][]string, []string, error) {
	if custom != nil {
		return custom(ctx, client)
	}
	containers, err := client.ListContainers(ctx, true)
	if err != nil {
		return nil, nil, err
	}
	refs := make(map[string][]string)
	var warnings []string
	for _, item := range containers {
		snapshot, err := client.InspectContainer(ctx, item.ID)
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("container %s: %v", item.ID, err))
			continue
		}
		for _, m := range snapshot.Mounts {
			if m.Type == "volume" && m.Name != "" {
				refs[m.Name] = append(refs[m.Name], item.ID)
			}
		}
	}
	return refs, warnings, nil
}

// Select retains only explicitly requested identities. Unknown keys invalidate the selection.
func (p Plan) Select(keys []Key) (Plan, error) {
	if p.origin != nil {
		if err := p.checkSeal(); err != nil {
			return Plan{}, err
		}
	}
	wanted := make(map[Key]bool, len(keys))
	for _, k := range keys {
		if k.ID == "" {
			return Plan{}, errors.New("empty resource identity")
		}
		wanted[k] = true
	}
	result := Plan{origin: p.origin, VolumeReferences: p.VolumeReferences, GeneratedAt: p.GeneratedAt, DockerEndpoint: p.DockerEndpoint, Scope: p.Scope, Warnings: p.Warnings}
	for _, v := range p.StoppedContainers {
		k := Key{pruneKindContainer, v.ID}
		if wanted[k] {
			result.StoppedContainers = append(result.StoppedContainers, v)
			addPositiveSize(&result.EstimatedBytes, v.Size)
			delete(wanted, k)
		}
	}
	for _, v := range p.DanglingImages {
		k := Key{pruneKindImage, v.ID}
		if wanted[k] {
			result.DanglingImages = append(result.DanglingImages, v)
			addPositiveSize(&result.EstimatedBytes, v.Size)
			delete(wanted, k)
		}
	}
	for _, v := range p.UnusedVolumes {
		k := Key{pruneKindVolume, v.Name}
		if wanted[k] {
			result.UnusedVolumes = append(result.UnusedVolumes, v)
			addPositiveSize(&result.EstimatedBytes, v.Size)
			delete(wanted, k)
		}
	}
	for _, v := range p.BuildCaches {
		k := Key{pruneKindBuildCache, v.ID}
		if wanted[k] {
			result.BuildCaches = append(result.BuildCaches, v)
			addPositiveSize(&result.EstimatedBytes, v.Size)
			delete(wanted, k)
		}
	}
	if len(wanted) > 0 {
		return Plan{}, errors.New("selection contains resources outside the preview")
	}
	if result.origin != nil {
		var err error
		result.seal, err = result.fingerprint()
		if err != nil {
			return Plan{}, err
		}
	}
	return result, nil
}

// Apply operates on the supplied selection once. Result separates confirmed removals,
// refusals, errors and operations whose effects could not be determined.
func Apply(ctx context.Context, client Client, plan Plan, opts ApplyOptions) (Result, error) {
	if target, real := client.(*dockerPruneService); real || plan.origin != nil {
		if !real || plan.origin == nil || target.cli != plan.origin.cli {
			return Result{}, fmt.Errorf("%w: preview belongs to another engine or was not made by this client", ErrRefused)
		}
		if err := plan.checkSeal(); err != nil {
			return Result{}, err
		}
	}
	if (len(plan.DanglingImages) > 0 || len(plan.UnusedVolumes) > 0) && !opts.AllowNonAtomic {
		return Result{}, errors.New("image and volume deletion requires acknowledgement of the non-atomic identity check")
	}
	return applyPlan(ctx, client, plan, opts)
}

func refused(ctx context.Context, opts ApplyOptions, result *Result, kind, id string) bool {
	if opts.Protected == nil {
		return false
	}
	reason, err := opts.Protected(ctx, Key{kind, id})
	if err != nil {
		reason = err.Error()
	}
	if reason == "" {
		return false
	}
	result.Failures = append(result.Failures, Failure{Kind: kind, ID: id, Error: reason, Refused: true})
	return true
}
