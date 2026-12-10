// Package runconfig converts a Docker Engine container inspection into structured
// configuration, docker run arguments and a Compose service.
package runconfig

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/Yui100901/docker-manager/sdk/sensitive"
	"github.com/moby/moby/api/types/container"
)

// Inspector reads from one caller-selected Docker Engine. Credentials, transport
// and the lifetime of that connection belong to the caller.
type Inspector interface {
	InspectContext(context.Context, string) (container.InspectResponse, error)
}

type Options struct {
	PreserveVolumes   bool
	FilterDefaultEnvs bool
	MergePorts        bool
	// RedactProfile accepts none, basic or strict. Empty selects none.
	RedactProfile string
}

// ErrIncompleteInspect indicates that the Engine omitted fields required for
// reconstruction. No partial configuration is returned in that case.
var ErrIncompleteInspect = errors.New("incomplete container inspection")

// Reverse obtains and normalizes one inspection on the supplied endpoint.
func Reverse(ctx context.Context, client Inspector, name string, opts Options) (ParsedResult, error) {
	if err := ctx.Err(); err != nil {
		return ParsedResult{}, err
	}
	if client == nil || strings.TrimSpace(name) == "" {
		return ParsedResult{}, errors.New("container inspector and container reference are required")
	}
	if _, err := sensitive.NormalizeProfile(opts.RedactProfile, false); err != nil {
		return ParsedResult{}, err
	}
	info, err := client.InspectContext(ctx, name)
	if err != nil {
		return ParsedResult{}, fmt.Errorf("inspect container %q: %w", name, err)
	}
	return Normalize(ctx, info, opts)
}

// Normalize accepts already-obtained Engine data. It performs no I/O and
// reports malformed optional port bindings in ParsedResult.Warnings.
func Normalize(ctx context.Context, info container.InspectResponse, opts Options) (ParsedResult, error) {
	if err := ctx.Err(); err != nil {
		return ParsedResult{}, err
	}
	if info.Config == nil || info.HostConfig == nil {
		return ParsedResult{}, ErrIncompleteInspect
	}
	if _, err := sensitive.NormalizeProfile(opts.RedactProfile, false); err != nil {
		return ParsedResult{}, err
	}
	parsed := NewParser(info, opts).ToResult()
	if err := ctx.Err(); err != nil {
		return ParsedResult{}, err
	}
	return parsed, nil
}
