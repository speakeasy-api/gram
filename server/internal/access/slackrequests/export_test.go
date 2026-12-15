package slackrequests

import "time"

// SetClickTimeout shortens the deadline a click's decision and reload run
// under, so tests can make them time out.
func SetClickTimeout(h *Interactions, timeout time.Duration) {
	h.clickTimeout = timeout
}
