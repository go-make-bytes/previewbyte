package routes

import (
	"encoding/base64"
	"errors"
	"strconv"

	"azugo.io/azugo"
	"github.com/valyala/fasthttp"

	pkerrors "github.com/gmb-lib/go-platform-kit/errors"

	"github.com/go-make-bytes/previewbyte/render"
)

// The by-value render route's query bounds. The width bound is the configured
// RENDER_MAX_WIDTH, so it is not a constant.
const (
	renderDefaultFrom  = 1
	renderDefaultCount = 4
	renderMaxCount     = 10
)

// renderQuery is the validated query of the by-value render route.
type renderQuery struct {
	from     int // one-based number of the first page asked for
	count    int
	format   string
	maxWidth int
}

// renderPages renders the pictures of a window of pages of the file in the request
// body. The caller sends the bytes; nothing is read from the document source and no
// subject token is needed, so a service that already holds a file's bytes can have
// them previewed without the person's token. It goes through exactly the engine
// path the by-reference routes use: the content sniff and allowlist, the page-count
// cap, the output-dimension cap (the asked maxWidth can only lower it), the render
// timeout and the instance pool.
//
// @operationId RenderPages
// @title Render pages of a file sent by value
// @description Renders the asked pages of the file in the request body to inert page images, or answers a typed not-renderable result.
// @param from query int false "One-based number of the first page (default 1)"
// @param count query int false "Number of pages, 1 to 10 (default 4)"
// @param format query string false "png (default) or jpeg"
// @param maxWidth query int false "Widest page in pixels, 1 up to the configured maximum (default the maximum)"
// @accept application/octet-stream
// @success 200 RenderedPages RenderedPages "The page pictures, or a not-renderable result"
// @failure 400 string string "A query value is not valid"
// @failure 401 {empty} "Unauthorized"
// @failure 403 {empty} "Forbidden"
// @failure 413 string string "The file is above the input size cap"
// @failure 502 string string "A render backend is unavailable"
// @resource Preview
// @route /api/v1/renders [post].
func (r *router) renderPages(ctx *azugo.Context) {
	cfg := r.Config().RenderConfig()

	q, ok := r.parseRenderQuery(ctx, cfg.MaxWidth)
	if !ok {
		return
	}

	// This route alone takes a body as large as a document: raise its limit from the
	// framework's default to the input cap. A body above it is refused with 413 by the
	// read itself, before a byte of it is parsed.
	ctx.SetMaxBodySize(int(cfg.InputMaxBytes))
	content, err := ctx.Body.Bytes()
	if err != nil {
		ctx.Error(err)

		return
	}

	// A file with no bytes is no document; the sniffer would call it empty text.
	if len(content) == 0 {
		ctx.JSON(NotRenderable{Reason: "unsupported_format"})

		return
	}

	sniff := render.Sniff(content)
	if !cfg.Supported(sniff) {
		ctx.JSON(NotRenderable{Reason: "unsupported_format", Mime: sniff})

		return
	}

	pages, err := r.Renderer().RenderPages(ctx.Unpooled(), render.Input{Bytes: content, Mime: sniff},
		q.from-1, q.count, render.PageOptions{MaxWidth: q.maxWidth, Format: q.format})
	if err != nil {
		if errors.Is(err, render.ErrUpstreamUnavailable) {
			r.upstreamUnavailable(ctx, err)

			return
		}
		if errors.Is(err, render.ErrBusy) {
			r.busy(ctx, err)

			return
		}
		if reason, ok := renderableReason(err); ok {
			ctx.JSON(NotRenderable{Reason: reason, Mime: sniff})

			return
		}
		r.renderFailed(ctx, err)

		return
	}

	out := RenderedPages{
		Renderable: true,
		PageCount:  pages.PageCount,
		From:       q.from,
		Pages:      make([]RenderedPage, 0, len(pages.Images)),
	}
	for i, img := range pages.Images {
		out.Pages = append(out.Pages, RenderedPage{
			Number: q.from + i,
			Width:  img.Width,
			Height: img.Height,
			Mime:   img.ContentType,
			Data:   base64.StdEncoding.EncodeToString(img.Bytes),
		})
	}

	// The pictures are a person's paper: nothing between here and the caller may keep them.
	ctx.Header.Set("Cache-Control", "no-store")
	ctx.JSON(out)
}

// parseRenderQuery validates the query: from >= 1, count 1 to 10, format png or
// jpeg, maxWidth 1 up to the configured maximum width. A missing (or empty) value
// takes its default; anything else that is not valid answers 400 and returns
// ok=false.
func (r *router) parseRenderQuery(ctx *azugo.Context, configuredMaxWidth int) (renderQuery, bool) {
	q := renderQuery{from: renderDefaultFrom, count: renderDefaultCount, format: render.FormatPNG, maxWidth: configuredMaxWidth}

	if !r.queryInt(ctx, "from", renderDefaultFrom, 1, 1<<30, &q.from) ||
		!r.queryInt(ctx, "count", renderDefaultCount, 1, renderMaxCount, &q.count) ||
		!r.queryInt(ctx, "maxWidth", configuredMaxWidth, 1, configuredMaxWidth, &q.maxWidth) {
		return q, false
	}

	if f := ctx.Query.StringOptional("format"); f != nil {
		if *f != render.FormatPNG && *f != render.FormatJPEG {
			r.invalidQuery(ctx, "format")

			return q, false
		}
		q.format = *f
	}

	return q, true
}

// queryInt reads one integer query value into dst: dflt when it is absent, else it
// must be a whole number within [lo, hi]. It answers 400 and returns false
// otherwise.
func (r *router) queryInt(ctx *azugo.Context, name string, dflt, lo, hi int, dst *int) bool {
	s := ctx.Query.StringOptional(name)
	if s == nil {
		*dst = dflt

		return true
	}
	n, err := strconv.Atoi(*s)
	if err != nil || n < lo || n > hi {
		r.invalidQuery(ctx, name)

		return false
	}
	*dst = n

	return true
}

// invalidQuery answers 400 err:preview:invalid for a query value that is not valid.
// The title is the public summary; the offending parameter's name rides the public
// detail (it is the caller's own parameter name, never anything of the file).
func (r *router) invalidQuery(ctx *azugo.Context, name string) {
	ctx.Error(pkerrors.NewProblem("err:preview:invalid",
		pkerrors.WithStatus(fasthttp.StatusBadRequest),
		pkerrors.WithTitle("The preview request is not valid"),
		pkerrors.WithPublicDetail("query parameter "+name+" is not valid")))
}
