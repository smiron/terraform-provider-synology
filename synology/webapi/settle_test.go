package webapi

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestSettle_StopsWhenDSMShowsTheWrite(t *testing.T) {
	calls := 0
	shown, err := SettleFor(
		context.Background(),
		time.Second,
		func(ctx context.Context) (bool, error) {
			calls++
			if !IsRepeatable(ctx) {
				t.Error("a read-back is a read: its context must be Repeatable")
			}
			return calls == 2, nil
		},
	)
	if !shown || err != nil || calls != 2 {
		t.Errorf("Settle = %v, %v after %d reads; want true, nil after 2", shown, err, calls)
	}
}

func TestSettle_GivesUpWithTheLastError(t *testing.T) {
	want := errors.New("DSM error 117")
	start := time.Now()
	shown, err := SettleFor(
		context.Background(),
		600*time.Millisecond,
		func(context.Context) (bool, error) {
			return false, want
		},
	)
	if shown || !errors.Is(err, want) {
		t.Errorf("Settle = %v, %v; want false, %v", shown, err, want)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("Settle kept reading for %s past a 600ms limit", elapsed)
	}
}
