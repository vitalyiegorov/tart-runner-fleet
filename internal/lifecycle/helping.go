package lifecycle

import (
	"context"
	"errors"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/githubscaleset"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/operations"
)

// helperSettles is how long a guest's runner has to connect and take the job
// before GitHub is asked to remove it. A waiting job reaches a new runner in
// seconds (measured, ADR 0115).
const helperSettles = time.Minute

type HelpingGuestStore interface {
	LiveInstances(context.Context) ([]operations.Instance, error)
	Advance(context.Context, StateChange) (operations.Instance, error)
	DrainIdleRunner(context.Context, operations.Instance) error
}

// HelpingGuests ends the guests that run jobs of another node's scale set. That
// node hears when such a job starts and ends, and this one does not, so it asks
// GitHub to remove the runner: GitHub refuses while a job holds it (ADR 0115).
type HelpingGuests struct {
	Store   HelpingGuestStore
	Control interface {
		Deregister(context.Context, operations.Instance) error
	}
	// Report names a component's failure: a runner was neither removed nor called busy.
	Report func(component, reason string)
}

// End asks about every guest that had time to take a job. Nothing is written before
// GitHub answered, so a crash or a failed write only means that it is asked again.
func (h HelpingGuests) End(ctx context.Context, now time.Time) error {
	guests, err := h.Store.LiveInstances(ctx)
	if err != nil {
		return nil //nolint:nilerr // the inventory reads the same rows next, and blocks the plan
	}
	for _, guest := range guests {
		waits := guest.State == operations.StateAssigned
		if guest.HelpsSet == 0 || (!waits && guest.State != operations.StateRunning) || now.Sub(guest.UpdatedAt) < helperSettles {
			continue
		}
		answer := validateOwned(guest, guest.ID)
		if answer == nil {
			answer = h.Control.Deregister(ctx, guest)
		}
		var err error
		switch reason := githubscaleset.RunnerFailureDetail(answer); {
		case reason == "":
			err = h.Store.DrainIdleRunner(ctx, guest)
		case ctx.Err() != nil:
			return ctx.Err() // the daemon stops, GitHub did not fail
		case reason != githubscaleset.ReasonRunnerBusy:
			h.Report("helping-guest", reason)
		case waits:
			_, err = h.Store.Advance(ctx, StateChange{InstanceID: guest.ID, ExpectedState: guest.State,
				ExpectedVersion: guest.Version, NextState: operations.StateRunning})
		}
		if err != nil && !errors.Is(err, operations.ErrConflict) { // it moved meanwhile
			return err
		}
	}
	return nil
}
