package calendar

import (
	"context"
	"testing"
	"time"
)

func TestLockSeriesSerializesSplits(t *testing.T) {
	unlock, err := lockSeries(context.Background(), "primary", "s1")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := lockSeries(ctx, "primary", "s1"); err == nil {
		t.Fatal("a second split of the same series did not wait")
	}
	other, err := lockSeries(context.Background(), "primary", "s2")
	if err != nil {
		t.Fatal("another series must not wait:", err)
	}
	other()
	got := make(chan struct{})
	go func() {
		u, err := lockSeries(context.Background(), "primary", "s1")
		if err == nil {
			u()
		}
		close(got)
	}()
	unlock()
	select {
	case <-got:
	case <-time.After(time.Second):
		t.Fatal("waiting split never ran")
	}
}
