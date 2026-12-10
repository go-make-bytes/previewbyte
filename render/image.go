package render

import (
	"bytes"
	"context"
	"image"
	_ "image/gif" // format registration for image.Decode/DecodeConfig
	"math"

	"golang.org/x/image/draw"
)

// maxImagePixels bounds the *declared* pixel count of an image before it is fully
// decoded: a tiny file can claim an enormous canvas (the raster equivalent of a
// decompression bomb), so the header is inspected first and an oversized claim is
// rejected before any pixel buffer is allocated.
const maxImagePixels = 64_000_000 // e.g. an 8000x8000 photo

// imageRenderer renders common raster images (already decoded by the Go standard
// library — no third-party parser, no untrusted input class beyond what the rest of
// the service already trusts). It has no engine pool, so a decode runs inline, bounded
// by the same size and dimension caps every other backend uses — and by a limiter of
// RENDER_POOL_SIZE concurrent decodes, because a decoded image of up to 64 million
// pixels is hundreds of megabytes that would otherwise be held once per request.
type imageRenderer struct {
	cfg   Config
	slots *slotLimiter
}

// NewImage builds the raster-image renderer.
func NewImage(cfg Config) Renderer {
	return &imageRenderer{cfg: cfg, slots: newSlotLimiter(cfg.PoolSize, cfg.Timeout)}
}

// header reads just the declared dimensions, without allocating the full image.
func header(in Input) (image.Config, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(in.Bytes))
	if err != nil {
		return image.Config{}, ErrUnsupportedFormat
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return image.Config{}, ErrUnsupportedFormat
	}
	if int64(cfg.Width)*int64(cfg.Height) > maxImagePixels {
		return image.Config{}, ErrTooLarge
	}

	return cfg, nil
}

// scaledDims returns the dimensions a page renders at: unchanged if already within
// maxWidth, else scaled down proportionally — the same clamp philosophy the PDF
// backend applies to DPI so a rendered page never exceeds the configured width. A
// size still outside the per-page output budget (a narrow, very tall image) is then
// scaled down into it, as the PDF backend lowers its DPI for a tall page.
func scaledDims(w, h, maxWidth int) (int, int) {
	if maxWidth > 0 && w > maxWidth {
		scale := float64(maxWidth) / float64(w)
		w, h = maxWidth, max(int(math.Round(float64(h)*scale)), 1)
	}

	return fitDimensions(w, h)
}

// Inspect reads the image header and reports its single rendered page.
func (r *imageRenderer) Inspect(_ context.Context, in Input) (*Document, error) {
	cfg, err := header(in)
	if err != nil {
		return nil, err
	}
	w, h := scaledDims(cfg.Width, cfg.Height, r.cfg.MaxWidth)

	return &Document{Format: "image", PageCount: 1, Pages: []PageDim{{Width: w, Height: h}}}, nil
}

// RenderPage decodes the image (page 0 only — an image has exactly one page) and
// re-encodes it to PNG: the caller never receives the original byte stream, only
// what Go's own encoder produced from the decoded pixels.
func (r *imageRenderer) RenderPage(_ context.Context, in Input, page int) (*Image, error) {
	if page != 0 {
		return nil, ErrPageOutOfRange
	}

	cfg, err := header(in)
	if err != nil {
		return nil, err
	}

	return r.renderDecoded(in, cfg, r.cfg.MaxWidth, FormatPNG)
}

// RenderPages renders the image's one page when the window holds it. The declared
// dimensions are checked first either way, so an oversized claim is refused even
// for a window that would hold nothing.
func (r *imageRenderer) RenderPages(_ context.Context, in Input, first, count int, opt PageOptions) (*Pages, error) {
	cfg, err := header(in)
	if err != nil {
		return nil, err
	}

	out := &Pages{PageCount: 1, First: first}
	if first > 0 || count < 1 {
		return out, nil
	}

	img, err := r.renderDecoded(in, cfg, opt.width(r.cfg.MaxWidth), opt.Format)
	if err != nil {
		return nil, err
	}
	out.Images = []Image{*img}

	return out, nil
}

// renderDecoded decodes the image, scales it down to maxWidth when it is wider, and
// re-encodes it. cfg is the already-checked header of in.
func (r *imageRenderer) renderDecoded(in Input, cfg image.Config, maxWidth int, format string) (*Image, error) {
	if err := r.slots.acquire(); err != nil {
		return nil, err
	}
	defer r.slots.release()

	src, _, err := image.Decode(bytes.NewReader(in.Bytes))
	if err != nil {
		return nil, ErrUnsupportedFormat
	}

	out := image.Image(src)
	w, h := scaledDims(cfg.Width, cfg.Height, maxWidth)
	if w != cfg.Width || h != cfg.Height {
		dst := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.CatmullRom.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Over, nil)
		out = dst
	}

	data, mime, err := encodeImage(out, format)
	if err != nil {
		return nil, err
	}
	b := out.Bounds()

	return &Image{Bytes: data, ContentType: mime, Width: b.Dx(), Height: b.Dy()}, nil
}

// Text reports no text layer: an image has nothing to extract. The bytes are still
// validated so a malformed input fails the same way on every endpoint.
func (r *imageRenderer) Text(_ context.Context, in Input) ([]string, error) {
	if _, err := header(in); err != nil {
		return nil, err
	}

	return nil, nil
}

// Ready always succeeds: there is no engine pool to warm up.
func (r *imageRenderer) Ready(_ context.Context) error { return nil }

// Close releases nothing — the renderer holds no resources.
func (r *imageRenderer) Close() {}
