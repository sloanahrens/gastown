package dashboard

import (
	"context"
	"time"
)

const executiveReadTimeout = 30 * time.Second

// pollExecutive reads the weekly report and holds the view it returned; a nil keeps the earlier view.
func (h *Hub) pollExecutive() {
	ctx, cancel := context.WithTimeout(context.Background(), executiveReadTimeout)
	defer cancel()
	e := h.cfg.Executive(ctx)
	if e == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.state.Executive = e
	h.publishLocked()
}
