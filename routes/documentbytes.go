package routes

import (
	"context"
	"errors"
	"time"

	"azugo.io/azugo"
	"golang.org/x/sync/semaphore"

	"github.com/go-make-bytes/previewbyte/clients"
	"github.com/go-make-bytes/previewbyte/render"
)

// documentBytes is what one request holds of the process's budget of document
// bytes (INPUT_HELD_MAX_BYTES). A document is held whole in memory while its
// request waits for a render engine or a conversion, so the engines' own limits do
// not bound the memory, and a count of requests would let two slow conversions of
// small documents hold up every other preview.
type documentBytes struct {
	budget *semaphore.Weighted
	wait   time.Duration
	taken  int64
}

// take reserves n bytes, waiting at most wait and only while ctx lives. Waiters
// are served in the order they came, so a large document is not passed over for
// ever by small ones; those behind it wait until it has its bytes or gives up.
func (d *documentBytes) take(ctx context.Context, n int64) error {
	ctx, cancel := context.WithTimeout(ctx, d.wait)
	defer cancel()

	if err := d.budget.Acquire(ctx, n); err != nil {
		return errors.Join(render.ErrBusy, err)
	}
	d.taken += n

	return nil
}

func (d *documentBytes) giveBack() {
	d.budget.Release(d.taken)
	d.taken = 0
}

// holdingDocument runs a route that reads a document from the source. The route's
// read takes the document's size from the budget before the first byte of it, and
// all of it is given back when the answer is made. The wait for the budget is as
// long as a request may wait for an engine (RENDER_TIMEOUT).
func (r *router) holdingDocument(route func(*azugo.Context, clients.Take)) azugo.RequestHandler {
	return func(ctx *azugo.Context) {
		held := &documentBytes{budget: r.documents, wait: r.Config().RenderTimeout}
		defer held.giveBack()

		route(ctx, held.take)
	}
}
