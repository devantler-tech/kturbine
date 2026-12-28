package notes

import (
	"context"
	"errors"
	"time"
)

// KeepLease renews a lease until its context ends, and fails once the lease is gone or about to lapse.
func KeepLease(ctx context.Context, lease *Lease) error {
	held := time.Now()
	renew := time.NewTicker(leaseRenewal)
	defer renew.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-renew.C:
			asked := time.Now()
			if _, err := lease.Refresh(ctx, leaseTime); err != nil {
				// The owning turn's cleanup cancels this tick as it ends.
				if ctx.Err() != nil {
					return nil
				}
				// A store that does not answer may be back at the next renewal. The run
				// ends before the lease can lapse, and at once if the store says it is gone.
				if errors.Is(err, errLeaseGone) || time.Since(held)+2*leaseRenewal > leaseLasts {
					return err
				}
				continue
			}
			held = asked
		}
	}
}

func releaseArchiveLease(ctx context.Context, lease *Lease) error {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	return lease.Unlock(cleanup)
}
