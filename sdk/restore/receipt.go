package restore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/network"
)

var (
	ErrConflict        = errors.New("restore conflict")
	ErrInvalidManifest = errors.New("invalid restore manifest")
	ErrUncertain       = errors.New("restore effect needs reconciliation")
)

type Outcome string

const (
	Pending   Outcome = "pending"
	Unknown   Outcome = "unknown"
	Committed Outcome = "committed"
)

type Item struct {
	DaemonID         string
	Kind, Name, Step string
	// A container transaction identifies both sides independently of mutable names.
	Owner, OriginalID, CandidateID, CandidateName, RollbackName string
	WasRunning                                                  bool
	ID, Fingerprint                                             string
	ImageProof                                                  *ImageProof `json:"image_proof,omitempty"`
	ImageLookup                                                 string      `json:"image_lookup,omitempty"`
	VolumeCreatedAt                                             string      `json:"volume_created_at,omitempty"`
	Outcome                                                     Outcome
}
type Receipt struct {
	DaemonID string
	Outcome  Outcome
	Items    []Item
}
type Observation struct {
	Exists, Matches, Owned          bool
	ID, Name                        string
	Running                         bool
	OriginalExists, OriginalRunning bool
	OriginalName                    string
}
type operation struct {
	Receipt
	record func(context.Context, Item) error
}

func (o Options) write(ctx context.Context, item Item) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if o.op == nil {
		return nil
	}
	item.DaemonID = o.op.DaemonID
	if item.Outcome == "" {
		item.Outcome = Unknown
	}
	o.op.Outcome = Unknown
	o.op.Items = append(o.op.Items, item)
	if o.op.record != nil {
		return o.op.record(ctx, item)
	}
	return nil
}
func fingerprint(v any) string {
	b, _ := json.Marshal(v)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
func unwrapEngine(e Engine) Engine {
	if l, ok := e.(*loggingEngine); ok {
		return l.Engine
	}
	return e
}

type imageReader interface {
	ImageIdentity(context.Context, string) (string, error)
}

func (e *MobyEngine) ImageIdentity(ctx context.Context, ref string) (string, error) {
	i, err := e.cli.ImageInspect(ctx, ref)
	return i.ID, err
}

// Reconcile observes the intended effect without creating, deleting, or replaying it.
// A matching shared network or volume proves availability, never exclusive ownership.
func Reconcile(ctx context.Context, e Engine, item Item) (Observation, error) {
	var o Observation
	if e == nil || item.Name == "" {
		return o, errors.New("engine and item identity required")
	}
	if err := verifyDaemon(ctx, e, item.DaemonID); err != nil {
		return o, err
	}
	var err error
	switch item.Kind {
	case "image":
		want := imageExpectation{sourceID: item.ID, proof: item.ImageProof}
		ref := item.Name
		if item.ImageLookup != "" {
			ref = item.ImageLookup
		}
		o.ID, o.Exists, err = want.resolve(ctx, e, ref)
		o.Matches = o.Exists && err == nil
		if errors.Is(err, ErrConflict) {
			return o, nil
		}
	case "network":
		n, readErr := e.InspectNetwork(ctx, item.Name)
		err = readErr
		o.ID = n.ID
		o.Name = n.Name
		o.Exists = err == nil
		o.Matches = o.Exists && (item.ID == "" || o.ID == item.ID) && networkReceiptMatches(n, item.Fingerprint)
	case "volume":
		v, readErr := e.InspectVolume(ctx, item.Name)
		err = readErr
		o.ID = v.Name
		o.Name = v.Name
		o.Exists = err == nil
		o.Matches = o.Exists && (item.VolumeCreatedAt == "" || v.CreatedAt == item.VolumeCreatedAt) && fingerprint(newRestoreVolumeFingerprint(v)) == item.Fingerprint
	case "container":
		if item.OriginalID != "" {
			old, readErr := e.InspectContainer(ctx, item.OriginalID)
			if readErr != nil && !cerrdefs.IsNotFound(readErr) {
				return o, readErr
			}
			if readErr == nil {
				if old.ID != item.OriginalID {
					return o, errors.New("original container identity changed")
				}
				o.OriginalExists = true
				o.OriginalName = normalizeContainerName(old.Name)
				o.OriginalRunning = old.State != nil && old.State.Running
			}
		}
		refs := []string{item.CandidateID}
		if item.CandidateID == "" {
			refs = []string{item.CandidateName, item.Name}
		}
		for _, ref := range refs {
			if ref == "" {
				continue
			}
			c, readErr := e.InspectContainer(ctx, ref)
			if cerrdefs.IsNotFound(readErr) {
				continue
			}
			if readErr != nil {
				return o, readErr
			}
			o.Name = normalizeContainerName(c.Name)
			o.ID = c.ID
			o.Exists = true
			o.Running = c.State != nil && c.State.Running
			o.Owned = item.Owner != "" && c.Config != nil && c.Config.Labels[OwnerLabel] == item.Owner && c.ID != "" && c.ID != item.OriginalID && (item.CandidateID == "" || item.CandidateID == c.ID)
			o.Matches = o.Owned && (o.Name == item.Name || o.Name == item.CandidateName)
			break
		}
	default:
		return o, fmt.Errorf("unknown resource kind %q", item.Kind)
	}
	if cerrdefs.IsNotFound(err) {
		return Observation{}, nil
	}
	return o, err
}

func networkReceiptMatches(n network.Inspect, saved string) bool {
	actual := newRestoreNetworkFingerprint(n)
	// Earlier receipts hashed the provider's raw gateway representation.
	return saved == fingerprint(effectiveNetworkDefinition(actual)) || saved == fingerprint(actual) || saved == fingerprint(normalizeBridgeGateways(actual, false))
}
