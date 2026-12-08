package gitleaks

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/speakeasy-api/gram/server/internal/scanners"
	"github.com/speakeasy-api/gram/server/internal/scanners/jsonyaml"
)

// blockingCheckoutCtx is a minimal context.Context whose Done() closes reached
// the second time it is observed. Scan checks ctx.Done() once in its upfront
// guard and once when it enters the blocking detector checkout select, so the
// second observation is a deterministic, sleep-free signal that the caller has
// committed to waiting on a detector — the exact state this test must reach
// before it cancels. Coupling to the call count keeps the test honest: if the
// checkout ever stopped observing ctx, reached would never close and the test
// would fail on its timeout rather than silently passing. It implements the
// interface directly (rather than wrapping a context) to avoid holding a
// context.Context in a struct field.
type blockingCheckoutCtx struct {
	mu       sync.Mutex
	calls    int
	canceled bool
	reached  chan struct{}
	done     chan struct{}
}

func (c *blockingCheckoutCtx) Deadline() (time.Time, bool) { return time.Time{}, false }

func (c *blockingCheckoutCtx) Value(any) any { return nil }

func (c *blockingCheckoutCtx) Done() <-chan struct{} {
	c.mu.Lock()
	c.calls++
	if c.calls == 2 {
		close(c.reached)
	}
	c.mu.Unlock()
	return c.done
}

func (c *blockingCheckoutCtx) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.canceled {
		return context.Canceled
	}
	return nil
}

func (c *blockingCheckoutCtx) cancel() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.canceled {
		c.canceled = true
		close(c.done)
	}
}

// TestScanCancelWhileWaiting verifies that Scan returns promptly when its
// context is canceled while it is blocked waiting for a detector — i.e. when
// concurrency is saturated and every slot is checked out. Before the checkout
// was made context-aware, a parked caller would stay blocked here indefinitely
// (until an unrelated Scan returned a detector), ignoring cancellation.
func TestScanCancelWhileWaiting(t *testing.T) {
	t.Parallel()

	s := NewScanner()

	// Drain every slot so the warm set is empty; the next checkout must block.
	held := make([]*detectorSet, 0, cap(s.detectors))
	for range cap(s.detectors) {
		held = append(held, <-s.detectors)
	}

	ctx := &blockingCheckoutCtx{reached: make(chan struct{}), done: make(chan struct{})}

	done := make(chan struct {
		result scanners.Result
		err    error
	}, 1)
	go func() {
		result, err := s.Scan(ctx, "AWS_ACCESS_KEY_ID=AKIAIOSFODNN7REALKEY")
		done <- struct {
			result scanners.Result
			err    error
		}{result: result, err: err}
	}()

	// Wait until Scan has parked on the blocking checkout, then cancel. With
	// every slot drained it cannot proceed except via cancellation, so this
	// exercises the context-aware receive rather than the upfront guard.
	select {
	case <-ctx.reached:
	case <-time.After(5 * time.Second):
		t.Fatal("Scan never reached the blocking detector checkout")
	}
	ctx.cancel()

	select {
	case response := <-done:
		if !errors.Is(response.err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", response.err)
		}
		if response.result.Completed {
			t.Fatal("canceled scan must not be completed")
		}
		if response.result.STokens <= 0 {
			t.Fatalf("counted STokens = %d, want positive count", response.result.STokens)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Scan did not return after its context was canceled while waiting for a detector")
	}

	// Cancellation must not have consumed a slot; the semaphore is intact.
	for _, d := range held {
		s.detectors <- d
	}
}

// A scan whose context ends while detecting returns no findings and the
// context error, so a caller cannot mistake it for a complete clean result.
func TestDetectFindingsStopsOnCancel(t *testing.T) {
	t.Parallel()
	d, err := newDetector()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, content := range []string{
		"api_key = Kc1Hd9Fs3Gw5Jy0PaQeRtYuIoZq8Lr2Vx",
		`{"api_key": "Kc1Hd9Fs3Gw5Jy0PaQeRtYuIoZq8Lr2Vx"}`,
	} {
		findings, err := detectFindings(ctx, d, content)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if findings != nil {
			t.Fatalf("findings = %v, want nil", findings)
		}
	}
}

// flipCtx never closes Done and reports Canceled from its nth Err call on, so
// a test can end the scan at each check in turn.
type flipCtx struct {
	calls, after int
}

func (c *flipCtx) Deadline() (time.Time, bool) { return time.Time{}, false }
func (c *flipCtx) Done() <-chan struct{}       { return nil }
func (c *flipCtx) Value(any) any               { return nil }

func (c *flipCtx) Err() error {
	c.calls++
	if c.calls > c.after {
		return context.Canceled
	}
	return nil
}

// Every context check in detectFindings, the last one after filtering
// included, stops the scan.
func TestDetectFindingsChecksContextAfterEachStep(t *testing.T) {
	t.Parallel()
	d, err := newDetector()
	if err != nil {
		t.Fatal(err)
	}
	jsonContent := `{"api_key": "Kc1Hd9Fs3Gw5Jy0PaQeRtYuIoZq8Lr2Vx", "note": "Gram-Key: Zq8Lr2Vx6Tn4Mb7Kc1Hd9Fs3Gw5Jy0P"}`
	yamlFindings := len(d.yaml.DetectString(jsonyaml.Reformat(jsonContent)))
	if yamlFindings < 2 {
		t.Fatalf("the JSON fixture must give the remap loop 2 or more findings, got %d", yamlFindings)
	}
	// Plain text: after the plain scan and after filtering. JSON: also before
	// the YAML scan, after it, and before each YAML finding is remapped.
	cases := map[string]int{
		"api_key = Kc1Hd9Fs3Gw5Jy0PaQeRtYuIoZq8Lr2Vx": 2,
		jsonContent: 4 + yamlFindings,
	}
	for content, checks := range cases {
		full := &flipCtx{calls: 0, after: 1 << 30}
		if _, err := detectFindings(full, d, content); err != nil {
			t.Fatalf("%q: %v", content, err)
		}
		if full.calls != checks {
			t.Fatalf("%q: %d context checks, want %d", content, full.calls, checks)
		}
		for after := range full.calls {
			ctx := &flipCtx{calls: 0, after: after}
			findings, err := detectFindings(ctx, d, content)
			if !errors.Is(err, context.Canceled) || findings != nil {
				t.Fatalf("%q, cancel after %d of %d checks: findings=%v err=%v", content, after, full.calls, findings, err)
			}
		}
	}
}
