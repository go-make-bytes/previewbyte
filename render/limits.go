package render

import (
	"math"
	"time"
)

// The per-page output budget. Width is bounded by Config.MaxWidth; these two bound
// the rest, so no page, however tall, becomes an enormous bitmap:
//
//   - maxPagePixels is the most pixels (width x height) one rendered page may have.
//     A 2048 x 3900 page fits; a page that would be larger is rendered at a lower
//     resolution (PDF) or scaled down (image) until it fits.
//   - maxPageSide is the longest side one rendered page may have. It keeps every
//     page encodable: JPEG cannot hold a side above 65,535 pixels.
const (
	maxPagePixels = 8_000_000
	maxPageSide   = 16_384
)

// fitsBudget reports whether a w x h page is inside the per-page output budget.
func fitsBudget(w, h int) bool {
	return int64(w)*int64(h) <= maxPagePixels && w <= maxPageSide && h <= maxPageSide
}

// fitDimensions scales w x h down, keeping the aspect ratio, until it is inside the
// per-page output budget; a size already inside it is returned as it is. Neither
// side goes below one pixel.
func fitDimensions(w, h int) (int, int) {
	if fitsBudget(w, h) {
		return w, h
	}

	scale := math.Min(
		math.Sqrt(float64(maxPagePixels)/(float64(w)*float64(h))),
		float64(maxPageSide)/float64(max(w, h)),
	)
	nw := max(int(math.Floor(float64(w)*scale)), 1)
	nh := max(int(math.Floor(float64(h)*scale)), 1)

	return nw, nh
}

// slotLimiter bounds how many jobs run at once in a backend that has no engine pool
// of its own. A job that cannot get a slot within the wait gives up with ErrBusy
// instead of queueing without limit.
type slotLimiter struct {
	slots chan struct{}
	wait  time.Duration
}

// newSlotLimiter builds a limiter of size slots (at least one) whose callers wait up
// to wait for one (no wait at all when it is zero or less).
func newSlotLimiter(size int, wait time.Duration) *slotLimiter {
	return &slotLimiter{slots: make(chan struct{}, max(size, 1)), wait: wait}
}

// acquire takes a slot, or returns ErrBusy when none frees up within the wait. A
// successful call must be paired with release.
func (l *slotLimiter) acquire() error {
	select {
	case l.slots <- struct{}{}:
		return nil
	default:
	}
	if l.wait <= 0 {
		return ErrBusy
	}

	timer := time.NewTimer(l.wait)
	defer timer.Stop()

	select {
	case l.slots <- struct{}{}:
		return nil
	case <-timer.C:
		return ErrBusy
	}
}

// release returns a slot taken by acquire.
func (l *slotLimiter) release() { <-l.slots }
