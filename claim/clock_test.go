package claim

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestLeaseClockJump(t *testing.T) {
	for _, back := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			var wall atomic.Int64
			wall.Store(int64(lease))
			c, err := open(t.TempDir(), func(string, ...string) (string, int, error) { return one, 0, nil }, 20*time.Minute, lease)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = c.Close() }()
			c.wall = wall.Load
			held, proof, err := c.Claim(context.Background(), task)
			if err != nil {
				t.Fatal(err)
			}
			if back {
				wall.Store(0)
			} else {
				wall.Add(int64(lease))
			}
			time.Sleep(time.Minute)
			if !errors.Is(context.Cause(held), ErrLost) {
				t.Error("working on an uncertain lease")
			}
			if err := c.Free(proof); err != nil {
				t.Fatal(err)
			}
		})
	}
}
