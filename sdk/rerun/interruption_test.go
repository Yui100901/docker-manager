package rerun

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
)

func TestPersistedCheckpointReconcilesWithoutReplaying(t *testing.T) {
	for _, phase := range []Phase{Create, Start, Cleanup} {
		t.Run(string(phase), func(t *testing.T) {
			ctx := context.Background()
			e := newFakeRerunService(true)
			p, err := Prepare(ctx, e, "demo")
			if err != nil {
				t.Fatal(err)
			}
			crash := errors.New("checkpoint interrupted")
			var stored []byte
			r, err := Apply(ctx, e, p, Options{Before: func(ctx context.Context, r Receipt) error {
				if r.Phase == phase {
					stored, err = json.Marshal(r)
					if err != nil {
						return err
					}
					return crash
				}
				return nil
			}})
			if !errors.Is(err, crash) || r.Outcome != Uncertain {
				t.Fatalf("%+v %v", r, err)
			}
			var recovered Receipt
			if err := json.Unmarshal(stored, &recovered); err != nil {
				t.Fatal(err)
			}
			before := len(e.calls)
			obs, err := Reconcile(ctx, e, recovered)
			if err != nil || obs.OriginalName != p.RollbackName || obs.Outcome != Uncertain {
				t.Fatalf("%+v %v", obs, err)
			}
			for _, call := range e.calls[before:] {
				if !strings.HasPrefix(call, "inspect:") {
					t.Fatal(call)
				}
			}
			if phase == Cleanup {
				done, err := Finish(ctx, e, recovered, nil)
				if err != nil || done.Outcome != Committed {
					t.Fatalf("%+v %v", done, err)
				}
				before = len(e.calls)
				again, err := Finish(ctx, e, recovered, nil)
				if err != nil || again.Outcome != Committed || slices.Contains(e.calls[before:], "remove:old-id:force=false:volumes=false") {
					t.Fatalf("duplicate removal: %+v %v", again, err)
				}
				return
			}
			done, err := Rollback(ctx, e, recovered)
			if err != nil || done.Outcome != RolledBack || e.items["demo"].ID != p.OriginalID || !e.items["demo"].State.Running {
				t.Fatalf("%+v %v", done, err)
			}
		})
	}
}

type lostRemoval struct {
	*fakeRerunService
	unreachable bool
}

func (e *lostRemoval) RemoveContext(ctx context.Context, id string, force, volumes bool) error {
	if err := e.fakeRerunService.RemoveContext(ctx, id, force, volumes); err != nil {
		return err
	}
	if id == "old-id" {
		e.unreachable = true
		return io.ErrUnexpectedEOF
	}
	return nil
}
func (e *lostRemoval) InspectContext(ctx context.Context, id string) (container.InspectResponse, error) {
	if e.unreachable {
		return container.InspectResponse{}, io.ErrUnexpectedEOF
	}
	return e.fakeRerunService.InspectContext(ctx, id)
}
func TestLostRemovalReplyLeavesPublishedCandidateAndRecoverableReceipt(t *testing.T) {
	ctx := context.Background()
	e := &lostRemoval{fakeRerunService: newFakeRerunService(true)}
	p, err := Prepare(ctx, e, "demo")
	if err != nil {
		t.Fatal(err)
	}
	r, err := Apply(ctx, e, p, Options{ReadyTimeout: time.Second})
	if err == nil || r.Outcome != Uncertain || r.Phase != Cleanup {
		t.Fatalf("%+v %v", r, err)
	}
	e.unreachable = false
	obs, err := Reconcile(ctx, e, r)
	if err != nil || obs.Outcome != Committed || obs.CandidateID != r.CandidateID {
		t.Fatalf("%+v %v", obs, err)
	}
	done, err := Rollback(ctx, e, r)
	if err == nil || done.Outcome != Committed || e.items["demo"].ID != r.CandidateID {
		t.Fatalf("%+v %v", done, err)
	}
}

func TestUnownedOrRenamedOriginalIsNeverDeleted(t *testing.T) {
	ctx := context.Background()
	e := newFakeRerunService(true)
	p, _ := Prepare(ctx, e, "demo")
	r, err := Apply(ctx, e, p, Options{Before: func(ctx context.Context, r Receipt) error {
		if r.Phase != Cleanup {
			return nil
		}
		return e.RenameContext(ctx, p.OriginalID, "foreign")
	}})
	if err == nil || r.Outcome != Uncertain || e.items["foreign"].ID != p.OriginalID {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := Rollback(ctx, e, r); err == nil {
		t.Fatal("accepted externally renamed original")
	}
	if e.items["demo"].ID != r.CandidateID || e.items["old-id"].ID != p.OriginalID {
		t.Fatal("externally changed state was removed")
	}
}

type otherDaemon struct{ *fakeRerunService }

func (e *otherDaemon) DaemonID(context.Context) (string, error) { return "different-daemon", nil }
func TestRerunReceiptCannotBeUsedOnAnotherDaemon(t *testing.T) {
	ctx := context.Background()
	a := newFakeRerunService(true)
	p, err := Prepare(ctx, a, "demo")
	if err != nil {
		t.Fatal(err)
	}
	b := &otherDaemon{newFakeRerunService(true)}
	r, err := Apply(ctx, b, p, Options{})
	if err == nil {
		t.Fatal("rerun applied to unrelated daemon")
	}
	if _, err := Rollback(ctx, b, r); err == nil {
		t.Fatal("foreign rollback allowed")
	}
	if _, err := Reconcile(ctx, b, r); err == nil {
		t.Fatal("foreign reconciliation allowed")
	}
	if len(b.calls) != 0 {
		t.Fatalf("queried or mutated unrelated daemon: %v", b.calls)
	}
}
