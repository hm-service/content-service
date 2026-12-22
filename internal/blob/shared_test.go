package blob

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sync/singleflight"
)

func TestSharedDoCoalescesConcurrentCalls(t *testing.T) {
	g := &singleflight.Group{}
	const callers = 24

	var calls atomic.Int32
	release := make(chan struct{})
	started := make(chan struct{})
	var once sync.Once

	values := make([]int, callers)
	errs := make([]error, callers)
	leaders := make([]bool, callers)

	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			values[i], leaders[i], errs[i] = sharedDo(context.Background(), g, "key", 5*time.Second, func(context.Context) (int, error) {
				calls.Add(1)
				once.Do(func() { close(started) })
				<-release
				return 42, nil
			})
		}(i)
	}

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("factory did not start")
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()

	if got := calls.Load(); got != 1 {
		t.Fatalf("factory calls = %d, want 1", got)
	}
	nLeaders := 0
	for i := range values {
		if errs[i] != nil {
			t.Fatalf("caller %d: %v", i, errs[i])
		}
		if values[i] != 42 {
			t.Fatalf("caller %d value = %d, want 42", i, values[i])
		}
		if leaders[i] {
			nLeaders++
		}
	}
	if nLeaders != 1 {
		t.Fatalf("leaders = %d, want exactly 1", nLeaders)
	}
}

func TestSharedDoRunsDifferentKeysIndependently(t *testing.T) {
	g := &singleflight.Group{}
	var calls atomic.Int32
	release := make(chan struct{})
	entered := make(chan struct{}, 2)

	for i := 0; i < 2; i++ {
		go func(i int) {
			_, _, _ = sharedDo(context.Background(), g, string(rune('a'+i)), 5*time.Second, func(context.Context) (int, error) {
				calls.Add(1)
				entered <- struct{}{}
				<-release
				return i, nil
			})
		}(i)
	}

	for i := 0; i < 2; i++ {
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("two different keys did not run in parallel")
		}
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("factory calls = %d, want 2", got)
	}
	close(release)
}

func TestSharedDoWaiterTimeoutLeavesSharedWorkRunning(t *testing.T) {
	g := &singleflight.Group{}
	release := make(chan struct{})
	started := make(chan struct{})

	var firstValue int
	var firstErr error
	firstDone := make(chan struct{})
	go func() {
		firstValue, _, firstErr = sharedDo(context.Background(), g, "key", 5*time.Second, func(context.Context) (int, error) {
			close(started)
			<-release
			return 7, nil
		})
		close(firstDone)
	}()
	<-started

	if _, _, err := sharedDo(context.Background(), g, "key", 20*time.Millisecond, func(context.Context) (int, error) {
		t.Fatal("waiter must not run the factory")
		return 0, nil
	}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiter error = %v, want ErrTimeout", err)
	}

	close(release)
	<-firstDone
	if firstErr != nil || firstValue != 7 {
		t.Fatalf("first caller = (%d, %v), want (7, nil)", firstValue, firstErr)
	}
}

func TestSharedDoLeaderCancellationDoesNotCancelSharedWork(t *testing.T) {
	g := &singleflight.Group{}
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32

	leaderErr := make(chan error, 1)
	go func() {
		_, _, err := sharedDo(ctx, g, "key", 5*time.Second, func(context.Context) (int, error) {
			calls.Add(1)
			close(started)
			<-release
			return 9, nil
		})
		leaderErr <- err
	}()

	<-started
	cancel()
	if err := <-leaderErr; !errors.Is(err, context.Canceled) {
		t.Fatalf("leader error = %v, want context.Canceled", err)
	}

	type result struct {
		value  int
		leader bool
		err    error
	}
	resCh := make(chan result, 1)
	go func() {
		value, leader, err := sharedDo(context.Background(), g, "key", 5*time.Second, func(context.Context) (int, error) {
			calls.Add(1)
			return -1, nil
		})
		resCh <- result{value, leader, err}
	}()
	time.Sleep(50 * time.Millisecond)
	close(release)
	res := <-resCh
	if res.err != nil || res.value != 9 || res.leader {
		t.Fatalf("survivor = (%d, %v, %v), want (9, false, nil)", res.value, res.leader, res.err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("factory calls = %d, want 1", got)
	}
}

func TestSharedDoRetriesAfterFactoryError(t *testing.T) {
	g := &singleflight.Group{}
	boom := errors.New("boom")
	if _, _, err := sharedDo(context.Background(), g, "key", time.Second, func(context.Context) (int, error) {
		return 0, boom
	}); !errors.Is(err, boom) {
		t.Fatalf("error = %v, want boom", err)
	}
	value, leader, err := sharedDo(context.Background(), g, "key", time.Second, func(context.Context) (int, error) {
		return 11, nil
	})
	if err != nil || value != 11 || !leader {
		t.Fatalf("retry = (%d, %v, %v), want (11, true, nil)", value, leader, err)
	}
}
