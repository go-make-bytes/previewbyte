package routes

import (
	"context"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	api "github.com/go-make-bytes/previewbyte"
	"github.com/go-make-bytes/previewbyte/render"

	"github.com/go-quicktest/qt"
)

// closingRenderer holds a request until let go and notes being closed under it.
type closingRenderer struct {
	fakeRenderer

	entered, let chan struct{}
	closed       atomic.Bool
}

func (c *closingRenderer) Inspect(context.Context, render.Input) (*render.Document, error) {
	close(c.entered)
	<-c.let
	if c.closed.Load() {
		return nil, render.ErrBusy
	}

	return &render.Document{Format: "pdf", PageCount: 1, Pages: []render.PageDim{{Width: 800, Height: 1000}}}, nil
}

func (c *closingRenderer) Close() { c.closed.Store(true) }

func dials(addr string) bool {
	c, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		return false
	}
	_ = c.Close()

	return true
}

// A request still being served when the service is stopped is rendered: the
// renderer is closed only after the last request is done.
func TestStopClosesTheRendererAfterTheRequestsInFlight(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	qt.Assert(t, qt.IsNil(err))
	addr := l.Addr().String()
	qt.Assert(t, qt.IsNil(l.Close()))
	t.Setenv("SERVER_URLS", "http://"+addr)

	rnd := &closingRenderer{entered: make(chan struct{}), let: make(chan struct{})}
	app := api.TestApp(t)
	app.SetRenderer(rnd)
	app.SetDocuments(fakeDocs(&countingDoer{}))
	qt.Assert(t, qt.IsNil(Init(app)))

	started := make(chan error, 1)
	go func() { started <- app.Start() }()
	within(t, "the server up", func() bool { return dials(addr) })

	answered := make(chan int, 1)
	go func() {
		req, err := http.NewRequest(http.MethodGet, "http://"+addr+"/api/v1/previews/doc-1", nil)
		if err != nil {
			answered <- 0

			return
		}
		req.Header.Set(hdrScopes, "preview:read")
		req.Header.Set("Authorization", bearer)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			answered <- 0

			return
		}
		_ = resp.Body.Close()
		answered <- resp.StatusCode
	}()
	<-rnd.entered

	stopped := make(chan struct{})
	go func() {
		app.Stop()
		close(stopped)
	}()
	// The stop is under way once no new connection is taken.
	within(t, "no new connections", func() bool { return !dials(addr) })
	close(rnd.let)

	<-stopped
	qt.Check(t, qt.Equals(<-answered, http.StatusOK))
	qt.Check(t, qt.IsNil(<-started))
	qt.Check(t, qt.IsTrue(rnd.closed.Load()))
}
