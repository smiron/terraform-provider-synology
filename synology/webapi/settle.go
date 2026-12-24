package webapi

import (
	"context"
	"time"
)

// SettleTime is how long Settle keeps reading a write back. A variable, so
// that tests need not wait.
var SettleTime = 10 * time.Second

// Settle reads a write back until DSM shows it: until read reports done, or
// SettleTime has passed. DSM answers some writes before it has carried them
// out (a package starting, a task scheduler reloading), so one read straight
// after a write can see the old value.
//
// It returns whether DSM showed the write, and the last error read returned
// when it did not. read is called with a Repeatable context.
func Settle(
	ctx context.Context,
	read func(ctx context.Context) (done bool, err error),
) (bool, error) {
	return SettleFor(ctx, SettleTime, read)
}

// SettleFor is Settle with its own time limit, for a write DSM takes longer
// to carry out, such as starting a package.
func SettleFor(
	ctx context.Context, limit time.Duration, read func(ctx context.Context) (done bool, err error),
) (bool, error) {
	ctx = Repeatable(ctx)
	deadline := time.Now().Add(limit)
	wait := 250 * time.Millisecond
	for {
		done, err := read(ctx)
		if done {
			return true, nil
		}
		if time.Now().Add(wait).After(deadline) {
			return false, err
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(wait):
		}
		if wait < 2*time.Second {
			wait *= 2
		}
	}
}
