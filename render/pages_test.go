package render

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-quicktest/qt"
)

// pagesPDF builds a valid PDF of n blank pages of w x h points, computing the
// cross-reference offsets so the document parses without the engine's repair path.
func pagesPDF(n, w, h int) []byte {
	var buf bytes.Buffer
	offsets := make([]int, n+3)

	buf.WriteString("%PDF-1.4\n")
	obj := func(i int, body string) {
		offsets[i] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", i, body)
	}

	obj(1, "<< /Type /Catalog /Pages 2 0 R >>")
	var kids strings.Builder
	for i := 0; i < n; i++ {
		fmt.Fprintf(&kids, "%d 0 R ", 3+i)
	}
	obj(2, fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", kids.String(), n))
	for i := 0; i < n; i++ {
		obj(3+i, fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %d %d] /Resources << >> >>", w, h))
	}

	xref := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n", n+3)
	buf.WriteString("0000000000 65535 f \n")
	for i := 1; i < n+3; i++ {
		fmt.Fprintf(&buf, "%010d 00000 n \n", offsets[i])
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", n+3, xref)

	return buf.Bytes()
}

// The width bound can only lower the configured maximum, never raise it.
func TestPageOptionsWidth(t *testing.T) {
	qt.Assert(t, qt.Equals(PageOptions{}.width(2048), 2048))
	qt.Assert(t, qt.Equals(PageOptions{MaxWidth: 300}.width(2048), 300))
	qt.Assert(t, qt.Equals(PageOptions{MaxWidth: 5000}.width(2048), 2048))
}

// A window renders only the asked pages of an A4 document, reports the whole
// document's page count, and encodes as the asked format within the asked width.
func TestPDFiumRenderPagesWindow(t *testing.T) {
	r := testRenderer(t)
	defer r.Close()

	ctx := context.Background()
	in := Input{Bytes: pagesPDF(3, 595, 842), Mime: "application/pdf"}

	got, err := r.RenderPages(ctx, in, 0, 2, PageOptions{})
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(got.PageCount, 3))
	qt.Assert(t, qt.Equals(got.First, 0))
	qt.Assert(t, qt.Equals(len(got.Images), 2))
	for _, img := range got.Images {
		qt.Assert(t, qt.Equals(img.ContentType, "image/png"))
		qt.Assert(t, qt.IsTrue(img.Width > 0 && img.Width <= 2048 && img.Height > 0))
	}

	got, err = r.RenderPages(ctx, in, 2, 5, PageOptions{})
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(len(got.Images), 1)) // only page 3 exists in the window

	got, err = r.RenderPages(ctx, in, 3, 4, PageOptions{})
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(got.PageCount, 3))
	qt.Assert(t, qt.Equals(len(got.Images), 0)) // a window past the last page is empty, not an error

	got, err = r.RenderPages(ctx, in, 0, 1, PageOptions{MaxWidth: 300, Format: FormatJPEG})
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(len(got.Images), 1))
	qt.Assert(t, qt.Equals(got.Images[0].ContentType, "image/jpeg"))
	qt.Assert(t, qt.IsTrue(got.Images[0].Width <= 300))
	cfg, format, err := image.DecodeConfig(bytes.NewReader(got.Images[0].Bytes))
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(format, "jpeg"))
	qt.Assert(t, qt.Equals(cfg.Width, got.Images[0].Width))
}

// The page-count cap is checked on the whole document, even for a one-page window.
func TestPDFiumRenderPagesTooManyPages(t *testing.T) {
	r := testRenderer(t) // MaxPages 100

	_, err := r.RenderPages(context.Background(), Input{Bytes: pagesPDF(101, 200, 200), Mime: "application/pdf"}, 0, 1, PageOptions{})
	qt.Assert(t, qt.IsTrue(errors.Is(err, ErrTooManyPages)))
}

// A document the engine cannot open is the unsupported-format outcome.
func TestPDFiumRenderPagesRejectsNonPDF(t *testing.T) {
	r := testRenderer(t)

	_, err := r.RenderPages(context.Background(), Input{Bytes: []byte("this is not a pdf at all"), Mime: "application/pdf"}, 0, 1, PageOptions{})
	qt.Assert(t, qt.IsTrue(errors.Is(err, ErrUnsupportedFormat)))
}

// An image is one page: the window holds it only when it starts at the first page,
// the declared-dimension guard holds even for an empty window, and a wider image is
// scaled down to the asked width.
func TestImageRenderPages(t *testing.T) {
	r := testImageRenderer(2048)
	ctx := context.Background()
	in := Input{Bytes: samplePNG(200, 100), Mime: "image/png"}

	got, err := r.RenderPages(ctx, in, 0, 4, PageOptions{MaxWidth: 50, Format: FormatJPEG})
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(got.PageCount, 1))
	qt.Assert(t, qt.Equals(len(got.Images), 1))
	qt.Assert(t, qt.Equals(got.Images[0].ContentType, "image/jpeg"))
	qt.Assert(t, qt.Equals(got.Images[0].Width, 50))
	qt.Assert(t, qt.Equals(got.Images[0].Height, 25))

	got, err = r.RenderPages(ctx, in, 1, 4, PageOptions{})
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(got.PageCount, 1))
	qt.Assert(t, qt.Equals(len(got.Images), 0))

	_, err = r.RenderPages(ctx, Input{Bytes: fakePNGHeader(9000, 9000), Mime: "image/png"}, 5, 1, PageOptions{})
	qt.Assert(t, qt.IsTrue(errors.Is(err, ErrTooLarge)))

	_, err = r.RenderPages(ctx, Input{Bytes: []byte("not an image at all"), Mime: "image/png"}, 0, 1, PageOptions{})
	qt.Assert(t, qt.IsTrue(errors.Is(err, ErrUnsupportedFormat)))
}

// JPEG has no alpha channel: a transparent PNG is composited onto white, not left
// to the encoder, which would turn transparent pixels black.
func TestImageRenderPagesJPEGFlattensTransparency(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 8, 8)) // fully transparent
	var raw bytes.Buffer
	qt.Assert(t, qt.IsNil(png.Encode(&raw, src)))

	got, err := testImageRenderer(2048).RenderPages(context.Background(),
		Input{Bytes: raw.Bytes(), Mime: "image/png"}, 0, 1, PageOptions{Format: FormatJPEG})
	qt.Assert(t, qt.IsNil(err))

	decoded, _, err := image.Decode(bytes.NewReader(got.Images[0].Bytes))
	qt.Assert(t, qt.IsNil(err))
	r, g, b, _ := color.RGBAModel.Convert(decoded.At(0, 0)).RGBA()
	qt.Assert(t, qt.IsTrue(r>>8 > 245 && g>>8 > 245 && b>>8 > 245))
}

// Plain text paginates once over the whole input; the window picks its pages and
// the asked width scales them down.
func TestTextRenderPages(t *testing.T) {
	r := NewText(Config{MaxWidth: 900, MaxPages: 100})
	ctx := context.Background()

	var src strings.Builder
	for i := 0; i < 120; i++ {
		fmt.Fprintf(&src, "line %d\n", i)
	}
	in := Input{Bytes: []byte(src.String()), Mime: "text/plain"}

	got, err := r.RenderPages(ctx, in, 1, 1, PageOptions{})
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(got.PageCount, 3)) // 120 lines at 56 a page
	qt.Assert(t, qt.Equals(len(got.Images), 1))
	qt.Assert(t, qt.Equals(got.Images[0].ContentType, "image/png"))
	qt.Assert(t, qt.Equals(got.Images[0].Width, 900))

	got, err = r.RenderPages(ctx, in, 0, 10, PageOptions{MaxWidth: 300, Format: FormatJPEG})
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(len(got.Images), 3))
	for _, img := range got.Images {
		qt.Assert(t, qt.Equals(img.ContentType, "image/jpeg"))
		qt.Assert(t, qt.Equals(img.Width, 300))
	}

	got, err = r.RenderPages(ctx, in, 3, 1, PageOptions{})
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(len(got.Images), 0))
}

// An unknown format never reaches the encoder through the route, but the encoder
// still refuses it rather than guessing.
func TestEncodeImageUnknownFormat(t *testing.T) {
	_, _, err := encodeImage(image.NewRGBA(image.Rect(0, 0, 1, 1)), "gif")
	qt.Assert(t, qt.IsNotNil(err))
}

// A render that runs past the timeout is stopped (the instance is killed), the
// caller gets the typed timeout outcome, and the next render on the same pool still
// works. The wait for an instance keeps its own, long timeout: only the render's is
// made tiny.
func TestPDFiumRenderTimeoutKillsAndPoolRecovers(t *testing.T) {
	r := testRenderer(t)
	engine, ok := shared.(*pdfiumRenderer)
	qt.Assert(t, qt.IsTrue(ok))
	slow := &pdfiumRenderer{pool: engine.pool, cfg: engine.cfg, renderTimeout: time.Millisecond}

	ctx := context.Background()
	heavy := Input{Bytes: pagesPDF(100, 595, 842), Mime: "application/pdf"}

	started := time.Now()
	_, err := slow.RenderPages(ctx, heavy, 0, 10, PageOptions{})
	qt.Assert(t, qt.IsTrue(errors.Is(err, ErrRenderTimeout)), qt.Commentf("%v", err))
	qt.Assert(t, qt.IsTrue(time.Since(started) < 10*time.Second)) // stopped, not run to the end

	_, err = slow.Inspect(ctx, heavy)
	qt.Assert(t, qt.IsTrue(errors.Is(err, ErrRenderTimeout)), qt.Commentf("%v", err))

	// The pool (one instance) builds a fresh worker and renders normally.
	got, err := r.RenderPages(ctx, Input{Bytes: pagesPDF(2, 200, 200), Mime: "application/pdf"}, 0, 2, PageOptions{})
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(len(got.Images), 2))
}

// A very tall page is rendered at a lower resolution so it fits the per-page pixel
// budget, and the dimensions Inspect reports are the ones the render produces; an
// ordinary A4 page is untouched.
func TestPDFiumTallPageScaledIntoBudget(t *testing.T) {
	r := testRenderer(t)
	ctx := context.Background()

	tall := Input{Bytes: pagesPDF(1, 595, 14400), Mime: "application/pdf"}
	doc, err := r.Inspect(ctx, tall)
	qt.Assert(t, qt.IsNil(err))

	got, err := r.RenderPages(ctx, tall, 0, 1, PageOptions{Format: FormatJPEG})
	qt.Assert(t, qt.IsNil(err))
	img := got.Images[0]
	qt.Assert(t, qt.IsTrue(fitsBudget(img.Width, img.Height)), qt.Commentf("%dx%d", img.Width, img.Height))
	qt.Assert(t, qt.IsTrue(img.Width < 1240)) // lowered from the 150 DPI an A4 width would get
	qt.Assert(t, qt.Equals(img.Width, doc.Pages[0].Width))
	qt.Assert(t, qt.Equals(img.Height, doc.Pages[0].Height))

	a4, err := r.Inspect(ctx, Input{Bytes: pagesPDF(1, 595, 842), Mime: "application/pdf"})
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(a4.Pages[0].Width, 1240))
}

// dpiForPage keeps every page, however extreme, inside the budget: pixel count and
// longest side.
func TestDPIForPageStaysInBudget(t *testing.T) {
	r := &pdfiumRenderer{cfg: Config{MaxDPI: 150}}

	for _, pg := range []struct{ w, h float64 }{
		{595, 842}, {595, 14400}, {100, 200000}, {14400, 14400}, {1, 1}, {3000, 20},
	} {
		dpi := r.dpiForPage(pg.w, pg.h, 2048)
		qt.Assert(t, qt.IsTrue(dpi >= 1 && dpi <= 150), qt.Commentf("%v: %d", pg, dpi))
		w, h := pixelsOf(pg.w, dpi), pixelsOf(pg.h, dpi)
		qt.Assert(t, qt.IsTrue(w <= 2048 || dpi == 1), qt.Commentf("%v: %dx%d", pg, w, h))
		qt.Assert(t, qt.IsTrue(fitsBudget(w, h) || dpi == 1), qt.Commentf("%v: %dx%d", pg, w, h))
	}
}

// fitDimensions scales into the budget keeping the aspect ratio, never below one
// pixel a side, and leaves a size already inside it alone.
func TestFitDimensions(t *testing.T) {
	w, h := fitDimensions(2000, 2000)
	qt.Assert(t, qt.IsTrue(w == 2000 && h == 2000))

	w, h = fitDimensions(4000, 4000)
	qt.Assert(t, qt.IsTrue(fitsBudget(w, h) && w == h), qt.Commentf("%dx%d", w, h))

	w, h = fitDimensions(10, 70000)
	qt.Assert(t, qt.IsTrue(fitsBudget(w, h) && w >= 1), qt.Commentf("%dx%d", w, h))

	w, h = fitDimensions(1, 60_000_000)
	qt.Assert(t, qt.IsTrue(w == 1 && h == maxPageSide), qt.Commentf("%dx%d", w, h))
}

// A narrow, very tall image is scaled into the budget instead of reaching the JPEG
// encoder as a page over its 65,535-pixel limit.
func TestImageNarrowTallScaledIntoBudget(t *testing.T) {
	var raw bytes.Buffer
	qt.Assert(t, qt.IsNil(png.Encode(&raw, image.NewRGBA(image.Rect(0, 0, 10, 70000)))))

	got, err := testImageRenderer(2048).RenderPages(context.Background(),
		Input{Bytes: raw.Bytes(), Mime: "image/png"}, 0, 1, PageOptions{Format: FormatJPEG})
	qt.Assert(t, qt.IsNil(err))
	img := got.Images[0]
	qt.Assert(t, qt.Equals(img.ContentType, "image/jpeg"))
	qt.Assert(t, qt.IsTrue(fitsBudget(img.Width, img.Height)), qt.Commentf("%dx%d", img.Width, img.Height))

	doc, err := testImageRenderer(2048).Inspect(context.Background(), Input{Bytes: raw.Bytes(), Mime: "image/png"})
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(doc.Pages[0].Height, img.Height))
}

// The limiter never lets more jobs run than it has slots, and a job that cannot get
// one within the wait gives up with ErrBusy.
func TestSlotLimiterBoundsConcurrency(t *testing.T) {
	const slots, jobs = 2, 24
	l := newSlotLimiter(slots, 10*time.Second)

	var inFlight, peak atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < jobs; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			qt.Check(t, qt.IsNil(l.acquire()))
			defer l.release()

			n := inFlight.Add(1)
			for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
			}
			time.Sleep(5 * time.Millisecond)
			inFlight.Add(-1)
		}()
	}
	wg.Wait()
	qt.Assert(t, qt.IsTrue(peak.Load() <= slots), qt.Commentf("peak %d", peak.Load()))
	qt.Assert(t, qt.IsTrue(peak.Load() >= 1))

	busy := newSlotLimiter(1, 20*time.Millisecond)
	qt.Assert(t, qt.IsNil(busy.acquire()))
	qt.Assert(t, qt.IsTrue(errors.Is(busy.acquire(), ErrBusy)))
	busy.release()
	qt.Assert(t, qt.IsNil(busy.acquire()))

	// No wait configured: a full limiter refuses at once.
	qt.Assert(t, qt.IsTrue(errors.Is(newSlotLimiter(0, 0).acquireTwice(), ErrBusy)))
}

// acquireTwice takes the only slot and then asks for another (test helper).
func (l *slotLimiter) acquireTwice() error {
	if err := l.acquire(); err != nil {
		return err
	}

	return l.acquire()
}

// The image backend's decodes are bounded by the limiter: with its one slot taken a
// render is refused ErrBusy, and it works again once the slot is free.
func TestImageRendererIsBoundedByTheLimiter(t *testing.T) {
	r := NewImage(Config{PoolSize: 1, Timeout: 20 * time.Millisecond, MaxDPI: 150, MaxWidth: 2048}).(*imageRenderer)
	in := Input{Bytes: samplePNG(8, 8), Mime: "image/png"}

	qt.Assert(t, qt.IsNil(r.slots.acquire()))
	_, err := r.RenderPages(context.Background(), in, 0, 1, PageOptions{})
	qt.Assert(t, qt.IsTrue(errors.Is(err, ErrBusy)))

	r.slots.release()
	got, err := r.RenderPages(context.Background(), in, 0, 1, PageOptions{})
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(len(got.Images), 1))
}
