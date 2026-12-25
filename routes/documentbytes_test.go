package routes

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	api "github.com/go-make-bytes/previewbyte"
	"github.com/go-make-bytes/previewbyte/render"

	"azugo.io/azugo"
	"github.com/gmb-lib/go-authbyte/authclient"
	"github.com/go-quicktest/qt"
	"github.com/valyala/fasthttp"
	"golang.org/x/sync/semaphore"
)

// slowPDF sniffs as a PDF; the held renderer never finishes it on its own.
var slowPDF = append(bytes.Clone(pdfBytes), "slow"...)

// countingDoer answers every content read with a small PDF (the slow one for a
// document whose id starts with "slow") and counts the reads. It keeps nothing
// else, so it serves requests at once.
type countingDoer struct {
	reads  atomic.Int32
	closed atomic.Int32

	status     int    // of a content read; 200 when zero
	content    []byte // of a content read; a PDF when nil
	undeclared bool   // the answer declares no length
	broken     bool   // the body fails after its first bytes
}

func (d *countingDoer) DoServiceOnBehalf(context.Context, string, string, string, string, string, string, http.Header, []byte) (*authclient.BackgroundResponse, error) {
	return &authclient.BackgroundResponse{StatusCode: http.StatusOK, Body: []byte(`{"id":"doc-1","mime":"application/pdf","size":10}`)}, nil
}

func (d *countingDoer) DoServiceOnBehalfStream(_ context.Context, _, _, _, _, _, url string, _ http.Header, _ []byte) (*authclient.StreamResponse, error) {
	d.reads.Add(1)

	content := d.content
	if content == nil {
		content = pdfBytes
		if strings.Contains(url, "/documents/slow") {
			content = slowPDF
		}
	}
	header := http.Header{}
	if !d.undeclared {
		header.Set("Content-Length", strconv.Itoa(len(content)))
	}
	body := io.Reader(bytes.NewReader(content))
	if d.broken {
		body = io.MultiReader(bytes.NewReader(content[:4]), failingReader{})
	}

	return &authclient.StreamResponse{
		StatusCode: orDefault(d.status),
		Header:     header,
		Body:       closeCounter{body, &d.closed},
	}, nil
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

type closeCounter struct {
	io.Reader

	closed *atomic.Int32
}

func (c closeCounter) Close() error {
	c.closed.Add(1)

	return nil
}

// heldRenderer keeps the slow document, or every document when all is set, until
// it is let go. It counts the bytes of the documents it has in hand.
type heldRenderer struct {
	fakeRenderer

	all    bool
	pause  time.Duration // how long any other document is kept
	panics atomic.Bool
	held   atomic.Int32
	bytes  atomic.Int64
	peak   atomic.Int64
	let    chan struct{}
}

func (h *heldRenderer) Inspect(_ context.Context, in render.Input) (*render.Document, error) {
	if h.panics.Load() {
		panic("renderer")
	}
	h.held.Add(1)
	now := h.bytes.Add(int64(len(in.Bytes)))
	defer h.bytes.Add(-int64(len(in.Bytes)))
	for p := h.peak.Load(); now > p && !h.peak.CompareAndSwap(p, now); p = h.peak.Load() {
	}
	if h.all || bytes.Equal(in.Bytes, slowPDF) {
		<-h.let
	}
	time.Sleep(h.pause)

	return &render.Document{Format: "pdf", PageCount: 1, Pages: []render.PageDim{{Width: 800, Height: 1000}}}, nil
}

func within(t *testing.T, what string, done func() bool) {
	t.Helper()

	for end := time.Now().Add(10 * time.Second); !done(); time.Sleep(10 * time.Millisecond) {
		qt.Assert(t, qt.IsTrue(time.Now().Before(end)), qt.Commentf("timed out: %s", what))
	}
}

// getter answers the status and body of one preview read, or zero when the call
// itself failed.
func getter(app *azugo.TestApp) func(path string) (int, string) {
	tc := app.TestClient()

	return func(path string) (int, string) {
		resp, err := tc.Get("/api/v1/previews/"+path, tc.WithHeader(hdrScopes, "preview:read"), tc.WithHeader("Authorization", bearer))
		if err != nil {
			return 0, err.Error()
		}
		defer fasthttp.ReleaseResponse(resp)

		return resp.StatusCode(), string(resp.Body())
	}
}

// atOnce starts n reads of one document and returns where their statuses arrive.
func atOnce(get func(string) (int, string), n int) <-chan int {
	statuses := make(chan int, n)
	for range n {
		go func() {
			status, _ := get("doc-1")
			statuses <- status
		}()
	}

	return statuses
}

// Two conversions that do not end leave a small document's preview answering.
func TestSlowConversionsDoNotHoldUpASmallDocument(t *testing.T) {
	t.Setenv("RENDER_POOL_SIZE", "2")
	t.Setenv("RENDER_TIMEOUT", "500ms")
	rnd := &heldRenderer{let: make(chan struct{})}
	app := testApp(t, fakeDocs(&countingDoer{}), rnd)
	app.Start(t)
	defer app.Stop()

	get := getter(app)
	slow := make(chan int, 2)
	for _, id := range []string{"slow-1", "slow-2"} {
		go func() {
			status, _ := get(id)
			slow <- status
		}()
	}
	within(t, "two conversions under way", func() bool { return rnd.held.Load() == 2 })

	status, body := get("doc-1")
	qt.Check(t, qt.Equals(status, fasthttp.StatusOK), qt.Commentf("%s", body))

	close(rnd.let)
	for range cap(slow) {
		qt.Check(t, qt.Equals(<-slow, fasthttp.StatusOK))
	}
}

// However many ask at once, the documents in hand never exceed the budget, and
// all are answered.
func TestDocumentBytesHeldStayWithinTheBudget(t *testing.T) {
	size := len(pdfBytes)
	t.Setenv("INPUT_MAX_BYTES", strconv.Itoa(size))
	t.Setenv("INPUT_HELD_MAX_BYTES", strconv.Itoa(3*size))
	doer := &countingDoer{}
	rnd := &heldRenderer{pause: 50 * time.Millisecond}
	app := testApp(t, fakeDocs(doer), rnd)
	app.Start(t)
	defer app.Stop()

	statuses := atOnce(getter(app), 24)
	for range cap(statuses) {
		qt.Check(t, qt.Equals(<-statuses, fasthttp.StatusOK))
	}
	qt.Check(t, qt.Equals(rnd.peak.Load(), int64(3*size)))
	qt.Check(t, qt.Equals(doer.closed.Load(), 24))
}

// A document takes the length it declares, and INPUT_MAX_BYTES when it declares
// none.
func TestDocumentWithoutADeclaredLengthTakesTheFullSize(t *testing.T) {
	for undeclared, together := range map[bool]int32{false: 3, true: 2} {
		t.Setenv("INPUT_MAX_BYTES", "1000")
		t.Setenv("INPUT_HELD_MAX_BYTES", "2000")
		rnd := &heldRenderer{all: true, let: make(chan struct{})}
		app := testApp(t, fakeDocs(&countingDoer{undeclared: undeclared}), rnd)
		app.Start(t)

		statuses := atOnce(getter(app), 3)
		within(t, "the documents held", func() bool { return rnd.held.Load() == together })
		// Time for another to be read, if nothing stopped it.
		time.Sleep(300 * time.Millisecond)
		qt.Check(t, qt.Equals(rnd.held.Load(), together), qt.Commentf("undeclared %v", undeclared))

		close(rnd.let)
		for range cap(statuses) {
			qt.Check(t, qt.Equals(<-statuses, fasthttp.StatusOK))
		}
		app.Stop()
	}
}

// A request that gets no room within the wait is busy, and its source answer is
// closed with the body unread.
func TestRequestWithoutRoomForItsDocumentIsBusy(t *testing.T) {
	t.Setenv("RENDER_TIMEOUT", "200ms")
	t.Setenv("INPUT_MAX_BYTES", "1000")
	t.Setenv("INPUT_HELD_MAX_BYTES", "1000")
	doer := &countingDoer{undeclared: true}
	rnd := &heldRenderer{all: true, let: make(chan struct{})}
	app := testApp(t, fakeDocs(doer), rnd)
	app.Start(t)
	defer app.Stop()

	get := getter(app)
	first := atOnce(get, 1)
	within(t, "the budget taken", func() bool { return rnd.held.Load() == 1 })

	for _, path := range []string{"doc-1", "doc-1/text", "doc-1/data-objects/a.pdf", "doc-1/data-objects/a.pdf/pages/0"} {
		status, body := get(path)
		qt.Check(t, qt.Equals(status, fasthttp.StatusServiceUnavailable), qt.Commentf("%s", path))
		qt.Check(t, qt.StringContains(body, "err:preview:busy"), qt.Commentf("%s", path))
	}
	// The first answer and the four that gave up.
	qt.Check(t, qt.Equals(doer.closed.Load(), 5))

	close(rnd.let)
	qt.Check(t, qt.Equals(<-first, fasthttp.StatusOK))
}

// What a request took is given back when the read fails part way, when the format
// is refused and when the renderer panics.
func TestDocumentBytesAreGivenBackOnEveryWayOut(t *testing.T) {
	t.Setenv("RENDER_TIMEOUT", "200ms")
	t.Setenv("INPUT_MAX_BYTES", "1000")
	t.Setenv("INPUT_HELD_MAX_BYTES", "1000")
	doer := &countingDoer{undeclared: true}
	rnd := &heldRenderer{}
	app := testApp(t, fakeDocs(doer), rnd)
	app.Start(t)
	defer app.Stop()

	get := getter(app)
	answers := func(path string, want int) {
		t.Helper()

		status, body := get(path)
		qt.Assert(t, qt.Equals(status, want), qt.Commentf("%s: %s", path, body))
	}

	doer.broken = true
	answers("doc-1", fasthttp.StatusBadGateway)
	answers("doc-1/pages/0", fasthttp.StatusBadGateway)
	doer.broken = false
	answers("doc-1", fasthttp.StatusOK)

	doer.content = unsupportedBytes
	answers("doc-1/pages/0", fasthttp.StatusUnsupportedMediaType)
	doer.content = nil
	answers("doc-1", fasthttp.StatusOK)

	rnd.panics.Store(true)
	answers("doc-1", fasthttp.StatusInternalServerError)
	rnd.panics.Store(false)
	answers("doc-1", fasthttp.StatusOK)
}

// The wait for room ends with its context.
func TestWaitForDocumentBytesEndsWithItsContext(t *testing.T) {
	budget := semaphore.NewWeighted(10)
	first := &documentBytes{budget: budget, wait: time.Minute}
	qt.Assert(t, qt.IsNil(first.take(context.Background(), 10)))

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	second := &documentBytes{budget: budget, wait: time.Minute}
	err := second.take(ctx, 1)
	qt.Check(t, qt.ErrorIs(err, render.ErrBusy))
	qt.Check(t, qt.ErrorIs(err, context.Canceled))
	second.giveBack()

	first.giveBack()
	qt.Check(t, qt.IsTrue(budget.TryAcquire(10)))
}

// A budget below the size of one document is refused at the start.
func TestDocumentBudgetBelowOneDocumentIsRefused(t *testing.T) {
	api.TestApp(t) // sets the environment of a test service
	t.Setenv("INPUT_MAX_BYTES", "1000")

	for value, refused := range map[string]bool{"999": true, "0": true, "1000": false, "": false} {
		t.Setenv("INPUT_HELD_MAX_BYTES", value)
		app, err := api.New(nil, "0.0.0-test")
		if refused {
			qt.Check(t, qt.IsNotNil(err), qt.Commentf("%q", value))

			continue
		}
		qt.Assert(t, qt.IsNil(err), qt.Commentf("%q", value))
		want := int64(1000)
		if value == "" {
			want = 2000
		}
		qt.Check(t, qt.Equals(app.Config().InputHeldMaxBytes, want), qt.Commentf("%q", value))
	}
}
