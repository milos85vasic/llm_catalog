package metadata

import (
	"sync"
	"testing"
	"time"
)

// TestRateLimiter_SerialisesConcurrentCallers is the regression test for a burst
// bug. wait() used to unlock around time.Sleep, so every concurrent caller computed
// the same wait from the same token level and they all woke together — with the
// parallel scan that meant a simultaneous blast of provider requests and 429
// storms at the start of a run.
func TestRateLimiter_SerialisesConcurrentCallers(t *testing.T) {
	const ratePerSecond = 50.0 // 20ms per request
	rl := newRateLimiter(ratePerSecond)

	const callers = 6

	var (
		mu    sync.Mutex
		times []time.Time
	)
	var wg sync.WaitGroup
	wg.Add(callers)
	start := make(chan struct{})

	for i := 0; i < callers; i++ {
		go func() {
			defer wg.Done()
			<-start // all goroutines contend at once
			rl.wait()
			mu.Lock()
			times = append(times, time.Now())
			mu.Unlock()
		}()
	}

	begin := time.Now()
	close(start)
	wg.Wait()
	elapsed := time.Since(begin)

	if len(times) != callers {
		t.Fatalf("recorded %d call times, want %d", len(times), callers)
	}

	// Six callers at 50/s must take at least ~100ms of serialised waiting. The
	// bursty version finished in roughly one interval because they all woke together.
	minExpected := time.Duration(float64(callers-1) / ratePerSecond * float64(time.Second))
	if elapsed < minExpected {
		t.Errorf("6 concurrent waiters completed in %v, want >= %v: they were not rate limited (burst)", elapsed, minExpected)
	}

	// No two callers may be admitted within half an interval of each other.
	for i := 1; i < len(times); i++ {
		gap := times[i].Sub(times[i-1])
		if gap < 0 {
			gap = -gap
		}
		if gap < 5*time.Millisecond {
			t.Errorf("calls %d and %d were admitted %v apart: not serialised", i-1, i, gap)
		}
	}
}

// TestRateLimiter_AllowsBurstUpToCapacity documents the intended behaviour: a
// fresh limiter may spend its initial bucket immediately.
func TestRateLimiter_AllowsBurstUpToCapacity(t *testing.T) {
	rl := newRateLimiter(1000)
	start := time.Now()
	for i := 0; i < 3; i++ {
		rl.wait()
	}
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Errorf("small burst took %v, want it served from the initial bucket", elapsed)
	}
}
