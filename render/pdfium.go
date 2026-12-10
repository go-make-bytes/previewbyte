package render

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync/atomic"
	"time"

	"github.com/klippa-app/go-pdfium"
	"github.com/klippa-app/go-pdfium/requests"
	"github.com/klippa-app/go-pdfium/webassembly"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"
)

// wasmMemoryPages caps one WebAssembly instance's linear memory: 16,384 pages of
// 64 KiB is 1 GiB. A document that needs more makes the allocation fail inside the
// sandbox (an unopenable document) instead of growing the service's memory.
const wasmMemoryPages = 16_384

// pdfiumRenderer renders PDF documents using PDFium compiled to WebAssembly and
// run inside the wazero runtime. The PDFium binary is embedded in the go-pdfium
// module (pinned via go.sum), so there is no external blob or runtime download.
//
// The WebAssembly runtime is the inner sandbox: the parser executes in an isolated
// linear-memory module with no ambient access to the network or filesystem, so a
// parser fault is contained to one job and cannot reach the host. The container
// around the service adds the outer sandbox (no egress, read-only filesystem,
// resource caps).
type pdfiumRenderer struct {
	pool pdfium.Pool
	cfg  Config

	// renderTimeout is how long one document may take, from claiming an instance's
	// document to the last page: past it the instance is killed. It is cfg.Timeout;
	// it is a field so a test can make it tiny without also shortening the wait for
	// a free instance.
	renderTimeout time.Duration
}

// pointsPerInch is the PDF user-space unit: 72 points = 1 inch.
const pointsPerInch = 72.0

// NewPDFium builds the renderer and its pool of WebAssembly instances. The pool is
// created once at startup; instances are claimed per render and returned after.
func NewPDFium(cfg Config) (Renderer, error) {
	pool, err := webassembly.Init(webassembly.Config{
		MinIdle:  1,
		MaxIdle:  cfg.PoolSize,
		MaxTotal: cfg.PoolSize,
		// The sandbox gets no host filesystem at all (the library's default would
		// mount the host's root): a document is handed over as bytes in memory.
		FSConfig: wazero.NewFSConfig(),
		// The bundled PDFium module needs the exception-handling core feature (the
		// library's own default; a custom config must repeat it). Closing on context
		// done is what lets Kill stop a render that is running; the memory limit caps
		// what one instance can grow to.
		RuntimeConfig: wazero.NewRuntimeConfig().
			WithCoreFeatures(api.CoreFeaturesV2 | experimental.CoreFeaturesExceptionHandling).
			WithCloseOnContextDone(true).
			WithMemoryLimitPages(wasmMemoryPages),
	})
	if err != nil {
		return nil, fmt.Errorf("init wasm pool: %w", err)
	}

	return &pdfiumRenderer{pool: pool, cfg: cfg, renderTimeout: cfg.Timeout}, nil
}

// instance claims a WebAssembly worker from the pool, bounded by the configured
// timeout. The caller must Close it to return it to the pool. A wait that ends
// without a free instance is ErrBusy.
func (r *pdfiumRenderer) instance() (pdfium.Pdfium, error) {
	inst, err := r.pool.GetInstance(r.cfg.Timeout)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, errors.Join(ErrBusy, err)
		}

		return nil, fmt.Errorf("acquire render instance: %w", err)
	}

	return inst, nil
}

// withDocument claims an instance, opens the bytes as a document, runs fn, then
// closes the document and returns the instance to the pool.
//
// The whole of it runs under the render timeout: when it expires the instance is
// killed (its WebAssembly execution is interrupted and the pool builds a fresh
// worker for the next job) and the outcome is ErrRenderTimeout, whatever the
// interrupted call reported.
func (r *pdfiumRenderer) withDocument(in Input, fn func(inst pdfium.Pdfium, doc *requests.FPDF_CloseDocument, count int) error) (err error) {
	inst, err := r.instance()
	if err != nil {
		return err
	}

	var killed atomic.Bool
	timer := time.AfterFunc(r.renderTimeout, func() {
		killed.Store(true)
		_ = inst.Kill()
	})
	defer func() {
		timer.Stop()
		if killed.Load() {
			// The instance was killed (and handed back to the pool) by the timer:
			// nothing may be called on it any more.
			err = ErrRenderTimeout

			return
		}
		_ = inst.Close()
	}()
	// A fault inside an engine call must not take the request down with it.
	defer func() {
		if p := recover(); p != nil && !killed.Load() {
			err = fmt.Errorf("render engine fault: %v", p)
		}
	}()

	data := in.Bytes
	opened, err := inst.OpenDocument(&requests.OpenDocument{File: &data})
	if err != nil {
		return ErrUnsupportedFormat
	}
	closeReq := &requests.FPDF_CloseDocument{Document: opened.Document}
	defer func() {
		if !killed.Load() {
			_, _ = inst.FPDF_CloseDocument(closeReq)
		}
	}()

	pc, err := inst.FPDF_GetPageCount(&requests.FPDF_GetPageCount{Document: opened.Document})
	if err != nil {
		return ErrUnsupportedFormat
	}
	if pc.PageCount > r.cfg.MaxPages {
		return ErrTooManyPages
	}

	return fn(inst, closeReq, pc.PageCount)
}

// dpiForPage returns the DPI to render a page at: the configured maximum, lowered
// until the page is no wider than maxWidth pixels and inside the per-page output
// budget (pixel count and longest side, see limits.go), so a very tall page is
// rendered smaller instead of as an enormous bitmap.
func (r *pdfiumRenderer) dpiForPage(widthPts, heightPts float64, maxWidth int) int {
	dpi := r.cfg.MaxDPI
	if widthPts > 0 {
		if byWidth := float64(maxWidth) / (widthPts / pointsPerInch); byWidth < float64(dpi) {
			dpi = int(math.Floor(byWidth))
		}
	}
	if widthPts > 0 && heightPts > 0 {
		byPixels := math.Floor(pointsPerInch * math.Sqrt(maxPagePixels/(widthPts*heightPts)))
		bySide := math.Floor(pointsPerInch * maxPageSide / math.Max(widthPts, heightPts))
		dpi = min(dpi, int(min(byPixels, bySide)))
		// The estimates ignore rounding to whole pixels: settle on the exact size.
		for dpi > 1 && !fitsBudget(pixelsOf(widthPts, dpi), pixelsOf(heightPts, dpi)) {
			dpi--
		}
	}

	return max(dpi, 1)
}

// pixelsOf is a length in points rendered at a DPI, in whole pixels. The engine
// rounds a fractional pixel up, so this does too: the size the budget is checked
// against and the manifest reports is the size of the bitmap that comes out.
func pixelsOf(points float64, dpi int) int {
	return int(math.Ceil(points * float64(dpi) / pointsPerInch))
}

// pageDim returns the rendered pixel size of a page at its effective DPI.
func (r *pdfiumRenderer) pageDim(inst pdfium.Pdfium, doc *requests.FPDF_CloseDocument, index int) (PageDim, error) {
	sz, err := inst.FPDF_GetPageSizeByIndex(&requests.FPDF_GetPageSizeByIndex{
		Document: doc.Document,
		Index:    index,
	})
	if err != nil {
		return PageDim{}, ErrUnsupportedFormat
	}
	dpi := r.dpiForPage(sz.Width, sz.Height, r.cfg.MaxWidth)

	return PageDim{Width: pixelsOf(sz.Width, dpi), Height: pixelsOf(sz.Height, dpi)}, nil
}

// Inspect opens the document and returns its page count and per-page dimensions.
func (r *pdfiumRenderer) Inspect(_ context.Context, in Input) (*Document, error) {
	out := &Document{Format: "pdf"}
	err := r.withDocument(in, func(inst pdfium.Pdfium, doc *requests.FPDF_CloseDocument, count int) error {
		out.PageCount = count
		out.Pages = make([]PageDim, 0, count)
		for i := 0; i < count; i++ {
			dim, err := r.pageDim(inst, doc, i)
			if err != nil {
				return err
			}
			out.Pages = append(out.Pages, dim)
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

// RenderPage rasterizes one zero-based page to an inert PNG image.
func (r *pdfiumRenderer) RenderPage(_ context.Context, in Input, page int) (*Image, error) {
	var out *Image
	err := r.withDocument(in, func(inst pdfium.Pdfium, doc *requests.FPDF_CloseDocument, count int) error {
		if page < 0 || page >= count {
			return ErrPageOutOfRange
		}

		img, err := r.renderIndex(inst, doc, page, r.cfg.MaxWidth, FormatPNG)
		if err != nil {
			return err
		}
		out = img

		return nil
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

// RenderPages rasterizes only the asked window of pages. The document is opened
// once and the page-count cap is checked on the whole document, but only the pages
// inside the window are rendered.
func (r *pdfiumRenderer) RenderPages(_ context.Context, in Input, first, count int, opt PageOptions) (*Pages, error) {
	out := &Pages{First: first}
	maxWidth := opt.width(r.cfg.MaxWidth)

	err := r.withDocument(in, func(inst pdfium.Pdfium, doc *requests.FPDF_CloseDocument, pageCount int) error {
		out.PageCount = pageCount
		for i := first; i < min(first+count, pageCount); i++ {
			img, err := r.renderIndex(inst, doc, i, maxWidth, opt.Format)
			if err != nil {
				return err
			}
			out.Images = append(out.Images, *img)
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

// renderIndex rasterizes the page at a zero-based index, no wider than maxWidth
// pixels, and encodes it. The index must already be inside the document.
func (r *pdfiumRenderer) renderIndex(inst pdfium.Pdfium, doc *requests.FPDF_CloseDocument, index, maxWidth int, format string) (*Image, error) {
	sz, err := inst.FPDF_GetPageSizeByIndex(&requests.FPDF_GetPageSizeByIndex{Document: doc.Document, Index: index})
	if err != nil {
		return nil, ErrUnsupportedFormat
	}
	dpi := r.dpiForPage(sz.Width, sz.Height, maxWidth)

	rendered, err := inst.RenderPageInDPI(&requests.RenderPageInDPI{
		DPI: dpi,
		Page: requests.Page{
			ByIndex: &requests.PageByIndex{Document: doc.Document, Index: index},
		},
	})
	if err != nil {
		return nil, ErrUnsupportedFormat
	}
	defer rendered.Cleanup()

	img := rendered.Result.RenderedImage
	data, mime, err := encodeImage(img, format)
	if err != nil {
		return nil, err
	}

	b := img.Bounds()

	return &Image{Bytes: data, ContentType: mime, Width: b.Dx(), Height: b.Dy()}, nil
}

// Text extracts the plain-text layer, one entry per page.
func (r *pdfiumRenderer) Text(_ context.Context, in Input) ([]string, error) {
	var out []string
	err := r.withDocument(in, func(inst pdfium.Pdfium, doc *requests.FPDF_CloseDocument, count int) error {
		out = make([]string, 0, count)
		for i := 0; i < count; i++ {
			txt, err := inst.GetPageText(&requests.GetPageText{
				Page: requests.Page{ByIndex: &requests.PageByIndex{Document: doc.Document, Index: i}},
			})
			if err != nil {
				return ErrUnsupportedFormat
			}
			out = append(out, txt.Text)
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

// Ready reports the engine pool can hand out a live instance.
func (r *pdfiumRenderer) Ready(_ context.Context) error {
	inst, err := r.instance()
	if err != nil {
		return err
	}
	_ = inst.Close()

	return nil
}

// Close releases the engine pool.
func (r *pdfiumRenderer) Close() {
	if r.pool != nil {
		_ = r.pool.Close()
	}
}
