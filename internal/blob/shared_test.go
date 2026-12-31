package blob

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sync/singleflight"
)

func TestSharedDo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var group singleflight.Group
		var calls atomic.Int32
		release := make(chan struct{})
		boom := errors.New("render failed")
		render := func(ctx context.Context) error {
			calls.Add(1)
			select {
			case <-release:
				return boom
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		leader, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- sharedDo(leader, &group, "a", time.Minute, render) }()
		synctest.Wait()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}

		var wg sync.WaitGroup
		for range 24 {
			wg.Go(func() {
				if err := sharedDo(t.Context(), &group, "a", time.Minute, render); !errors.Is(err, boom) {
					t.Errorf("shared error: %v", err)
				}
			})
		}
		synctest.Wait()
		if err := sharedDo(t.Context(), &group, "a", time.Second, render); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		ok := func(context.Context) error { return nil }
		if err := sharedDo(t.Context(), &group, "b", time.Minute, ok); err != nil {
			t.Fatal(err)
		}
		close(release)
		wg.Wait()
		if calls.Load() != 1 {
			t.Fatalf("got %d renders", calls.Load())
		}
		if err := sharedDo(t.Context(), &group, "a", time.Minute, ok); err != nil {
			t.Fatalf("retry: %v", err)
		}
	})
}
