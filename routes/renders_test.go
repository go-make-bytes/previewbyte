package routes

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	api "github.com/go-make-bytes/previewbyte"
	"github.com/go-make-bytes/previewbyte/render"

	"azugo.io/azugo"
	"github.com/go-quicktest/qt"
	"github.com/valyala/fasthttp"

	"github.com/gmb-lib/go-sec-events/secevents"
)

// Starting the PDF engine's pool compiles the whole WebAssembly module, which takes
// seconds (many more under the race detector), so every test that needs the real
// engine shares one renderer, started on first use and closed by TestMain.
var (
	sharedOnce sync.Once
	shared     render.Renderer
	sharedErr  error
)

// keptOpen hands the shared renderer to a test: its Close leaves the pool running
// for the tests after it.
type keptOpen struct{ render.Renderer }

func (keptOpen) Close() {}

func TestMain(m *testing.M) {
	code := m.Run()
	if shared != nil {
		shared.Close()
	}
	os.Exit(code)
}

func realRenderer(t testing.TB) render.Renderer {
	t.Helper()
	sharedOnce.Do(func() {
		shared, sharedErr = render.NewDispatch(render.Config{
			PoolSize: 1, MaxDPI: 150, MaxWidth: 2048, ImageFormat: "png",
			Timeout: 20 * time.Second, MaxPages: 100, InputMaxBytes: 64 << 20,
		})
	})
	qt.Assert(t, qt.IsNil(sharedErr))

	return keptOpen{shared}
}

// renderApp builds a test app around a renderer, with no document source at all
// (the by-value route must not need one). env overrides the service configuration
// (the render caps) before it is read; a non-nil sink collects the security events.
func renderApp(t testing.TB, rnd render.Renderer, env map[string]string, sink *capturingSink) *azugo.TestApp {
	t.Helper()
	for k, v := range env {
		t.Setenv(k, v)
	}

	app := api.TestApp(t)
	app.SetRenderer(rnd)
	if sink != nil {
		app.SetSecEvents(secevents.NewEmitter(sink))
	}
	qt.Assert(t, qt.IsNil(Init(app)))

	return azugo.NewTestApp(app.App)
}

// postRender sends body to the by-value route as a caller holding preview:read
// (and no subject token) would, and returns the status and the answer's body.
func postRender(t testing.TB, app *azugo.TestApp, query string, body []byte, headers ...string) (int, []byte) {
	t.Helper()

	tc := app.TestClient()
	opts := []azugo.TestClientOption{tc.WithHeader(hdrScopes, "preview:read")}
	for i := 0; i+1 < len(headers); i += 2 {
		opts = append(opts, tc.WithHeader(headers[i], headers[i+1]))
	}

	resp, err := tc.Post("/api/v1/renders"+query, body, opts...)
	qt.Assert(t, qt.IsNil(err))
	defer fasthttp.ReleaseResponse(resp)

	out, err := resp.BodyUncompressed()
	qt.Assert(t, qt.IsNil(err))

	return resp.StatusCode(), append([]byte(nil), out...)
}

func decodeRendered(t testing.TB, body []byte) RenderedPages {
	t.Helper()

	var out RenderedPages
	qt.Assert(t, qt.IsNil(json.Unmarshal(body, &out)), qt.Commentf(string(body)))

	return out
}

func decodeNotRenderable(t testing.TB, body []byte) NotRenderable {
	t.Helper()

	var out NotRenderable
	qt.Assert(t, qt.IsNil(json.Unmarshal(body, &out)), qt.Commentf(string(body)))

	return out
}

// pictureOf decodes a page's base64 picture and checks it is the format the page
// says it is, with the size the page says it has.
func pictureOf(t testing.TB, p RenderedPage) image.Image {
	t.Helper()

	raw, err := base64.StdEncoding.DecodeString(p.Data)
	qt.Assert(t, qt.IsNil(err))

	img, format, err := image.Decode(bytes.NewReader(raw))
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals("image/"+format, p.Mime))
	qt.Assert(t, qt.Equals(img.Bounds().Dx(), p.Width))
	qt.Assert(t, qt.Equals(img.Bounds().Dy(), p.Height))

	return img
}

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

func samplePNG(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 10, A: 255})
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)

	return buf.Bytes()
}

func sampleJPEG(w, h int) []byte {
	var buf bytes.Buffer
	_ = jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, w, h)), nil)

	return buf.Bytes()
}

// fakePNGHeader is a PNG signature and IHDR chunk only, declaring the given
// dimensions: a few dozen bytes that claim an enormous canvas, the raster
// equivalent of a decompression bomb.
func fakePNGHeader(w, h uint32) []byte {
	var buf bytes.Buffer
	buf.Write([]byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A})

	data := make([]byte, 13)
	binary.BigEndian.PutUint32(data[0:4], w)
	binary.BigEndian.PutUint32(data[4:8], h)
	data[8] = 8 // bit depth
	data[9] = 6 // color type: truecolor + alpha

	var lenB, crcB [4]byte
	binary.BigEndian.PutUint32(lenB[:], uint32(len(data)))
	buf.Write(lenB[:])
	buf.WriteString("IHDR")
	buf.Write(data)
	crc := crc32.NewIEEE()
	_, _ = crc.Write([]byte("IHDR"))
	_, _ = crc.Write(data)
	binary.BigEndian.PutUint32(crcB[:], crc.Sum32())
	buf.Write(crcB[:])

	return buf.Bytes()
}

// paddedPNG is a valid PNG followed by zero bytes up to size: the decoders stop at
// the end of the image, so it renders as the small image it is while being as large
// as the test needs the body to be.
func paddedPNG(size int) []byte {
	img := samplePNG(4, 4)

	return append(img, make([]byte, size-len(img))...)
}

// A one-page scan, a two-page PDF, a JPEG photo and a PNG all come back as page
// pictures no wider than the asked width, as the asked format. The caller sends no
// subject token and the service has no document source: neither is needed.
func TestRenderPartitionsOfFiles(t *testing.T) {
	app := renderApp(t, realRenderer(t), nil, nil)
	app.Start(t)
	defer app.Stop()

	t.Run("one-page PDF", func(t *testing.T) {
		status, body := postRender(t, app, "", pagesPDF(1, 595, 842))
		qt.Assert(t, qt.Equals(status, fasthttp.StatusOK))
		out := decodeRendered(t, body)
		qt.Assert(t, qt.IsTrue(out.Renderable))
		qt.Assert(t, qt.Equals(out.PageCount, 1))
		qt.Assert(t, qt.Equals(out.From, 1))
		qt.Assert(t, qt.Equals(len(out.Pages), 1))
		qt.Assert(t, qt.Equals(out.Pages[0].Number, 1))
		qt.Assert(t, qt.Equals(out.Pages[0].Mime, "image/png"))
		qt.Assert(t, qt.IsTrue(out.Pages[0].Width > 0 && out.Pages[0].Width <= 2048))
		_ = pictureOf(t, out.Pages[0])
	})

	t.Run("two-page PDF answers both, as JPEG within maxWidth", func(t *testing.T) {
		status, body := postRender(t, app, "?format=jpeg&maxWidth=300", pagesPDF(2, 595, 842))
		qt.Assert(t, qt.Equals(status, fasthttp.StatusOK))
		out := decodeRendered(t, body)
		qt.Assert(t, qt.Equals(out.PageCount, 2))
		qt.Assert(t, qt.Equals(len(out.Pages), 2))
		for i, p := range out.Pages {
			qt.Assert(t, qt.Equals(p.Number, i+1))
			qt.Assert(t, qt.Equals(p.Mime, "image/jpeg"))
			qt.Assert(t, qt.IsTrue(p.Width <= 300))
			_ = pictureOf(t, p)
		}
	})

	t.Run("JPEG photo scaled to maxWidth", func(t *testing.T) {
		status, body := postRender(t, app, "?maxWidth=100", sampleJPEG(400, 300))
		qt.Assert(t, qt.Equals(status, fasthttp.StatusOK))
		out := decodeRendered(t, body)
		qt.Assert(t, qt.Equals(out.PageCount, 1))
		qt.Assert(t, qt.Equals(len(out.Pages), 1))
		qt.Assert(t, qt.Equals(out.Pages[0].Width, 100))
		qt.Assert(t, qt.Equals(out.Pages[0].Height, 75))
		qt.Assert(t, qt.Equals(out.Pages[0].Mime, "image/png")) // the default format
		_ = pictureOf(t, out.Pages[0])
	})

	t.Run("PNG as JPEG", func(t *testing.T) {
		status, body := postRender(t, app, "?format=jpeg", samplePNG(20, 10))
		qt.Assert(t, qt.Equals(status, fasthttp.StatusOK))
		out := decodeRendered(t, body)
		qt.Assert(t, qt.Equals(len(out.Pages), 1))
		qt.Assert(t, qt.Equals(out.Pages[0].Mime, "image/jpeg"))
		qt.Assert(t, qt.Equals(out.Pages[0].Width, 20))
		qt.Assert(t, qt.Equals(out.Pages[0].Height, 10))
		_ = pictureOf(t, out.Pages[0])
	})
}

// The window picks pages: from and count move through a document, and a window
// past the last page is an empty list (not null) with the page count still told.
func TestRenderWindowOfPages(t *testing.T) {
	app := renderApp(t, realRenderer(t), nil, nil)
	app.Start(t)
	defer app.Stop()

	doc := pagesPDF(3, 200, 200)

	status, body := postRender(t, app, "?from=2&count=1", doc)
	qt.Assert(t, qt.Equals(status, fasthttp.StatusOK))
	out := decodeRendered(t, body)
	qt.Assert(t, qt.Equals(out.PageCount, 3))
	qt.Assert(t, qt.Equals(out.From, 2))
	qt.Assert(t, qt.Equals(len(out.Pages), 1))
	qt.Assert(t, qt.Equals(out.Pages[0].Number, 2))

	status, body = postRender(t, app, "?from=3&count=10", doc)
	qt.Assert(t, qt.Equals(status, fasthttp.StatusOK))
	out = decodeRendered(t, body)
	qt.Assert(t, qt.Equals(len(out.Pages), 1)) // only page 3 is left
	qt.Assert(t, qt.Equals(out.Pages[0].Number, 3))

	status, body = postRender(t, app, "?from=4", doc)
	qt.Assert(t, qt.Equals(status, fasthttp.StatusOK))
	var raw map[string]json.RawMessage
	qt.Assert(t, qt.IsNil(json.Unmarshal(body, &raw)))
	qt.Assert(t, qt.Equals(string(raw["pages"]), "[]"))
	out = decodeRendered(t, body)
	qt.Assert(t, qt.IsTrue(out.Renderable))
	qt.Assert(t, qt.Equals(out.PageCount, 3))
	qt.Assert(t, qt.Equals(out.From, 4))

	// An image is one page: from 2 is past it.
	status, body = postRender(t, app, "?from=2", samplePNG(8, 8))
	qt.Assert(t, qt.Equals(status, fasthttp.StatusOK))
	out = decodeRendered(t, body)
	qt.Assert(t, qt.Equals(out.PageCount, 1))
	qt.Assert(t, qt.Equals(len(out.Pages), 0))
}

// A file the service will not render is a typed 200 not-renderable result, as the
// manifest answers it: a text file with a .pdf name or a PDF content type is
// sniffed for what it is (and refused when text is not on the allowlist), an image
// that claims a huge canvas is refused before a pixel is allocated, and a document
// with more pages than the cap is refused.
func TestRenderNotRenderable(t *testing.T) {
	// Text is left off the allowlist for this app: the declared type and any file
	// name are never trusted, so a text file sent as application/pdf is just text.
	app := renderApp(t, realRenderer(t),
		map[string]string{"SUPPORTED_MIME": "application/pdf,image/png,image/jpeg,image/gif"}, nil)
	app.Start(t)
	defer app.Stop()

	t.Run("a text file sent as a PDF", func(t *testing.T) {
		status, body := postRender(t, app, "", []byte("This is a text file named invoice.pdf\nand nothing more.\n"),
			"Content-Type", "application/pdf")
		qt.Assert(t, qt.Equals(status, fasthttp.StatusOK))
		nr := decodeNotRenderable(t, body)
		qt.Assert(t, qt.IsFalse(nr.Renderable))
		qt.Assert(t, qt.Equals(nr.Reason, "unsupported_format"))
		qt.Assert(t, qt.Equals(nr.Mime, "text/plain"))
	})

	t.Run("a declared-dimension image bomb", func(t *testing.T) {
		status, body := postRender(t, app, "", fakePNGHeader(9000, 9000))
		qt.Assert(t, qt.Equals(status, fasthttp.StatusOK))
		nr := decodeNotRenderable(t, body)
		qt.Assert(t, qt.IsFalse(nr.Renderable))
		qt.Assert(t, qt.Equals(nr.Reason, "too_large"))
		qt.Assert(t, qt.Equals(nr.Mime, "image/png"))
	})

	t.Run("more pages than the cap", func(t *testing.T) {
		status, body := postRender(t, app, "?count=1", pagesPDF(101, 100, 100)) // the cap is 100
		qt.Assert(t, qt.Equals(status, fasthttp.StatusOK))
		nr := decodeNotRenderable(t, body)
		qt.Assert(t, qt.IsFalse(nr.Renderable))
		qt.Assert(t, qt.Equals(nr.Reason, "too_many_pages"))
		qt.Assert(t, qt.Equals(nr.Mime, "application/pdf"))
	})

	t.Run("a binary file of no known kind", func(t *testing.T) {
		status, body := postRender(t, app, "", []byte{0x00, 0x01, 0x02, 0x03, 0xff, 0xfe, 0xfd, 0x10})
		qt.Assert(t, qt.Equals(status, fasthttp.StatusOK))
		nr := decodeNotRenderable(t, body)
		qt.Assert(t, qt.IsFalse(nr.Renderable))
		qt.Assert(t, qt.Equals(nr.Reason, "unsupported_format"))
	})

	t.Run("no bytes at all", func(t *testing.T) {
		status, body := postRender(t, app, "", nil)
		qt.Assert(t, qt.Equals(status, fasthttp.StatusOK))
		nr := decodeNotRenderable(t, body)
		qt.Assert(t, qt.IsFalse(nr.Renderable))
		qt.Assert(t, qt.Equals(nr.Reason, "unsupported_format"))
	})
}

// The body limit is raised for this route only, to INPUT_MAX_BYTES: a body above the
// framework's default 4 MiB is taken up to the cap, and one byte over the cap is
// refused 413 before the engine is asked anything.
func TestRenderBodyLimit(t *testing.T) {
	const limit = 6 << 20 // above the framework's 4 MiB default

	t.Run("up to the cap is rendered", func(t *testing.T) {
		app := renderApp(t, realRenderer(t), map[string]string{"INPUT_MAX_BYTES": fmt.Sprint(limit)}, nil)
		app.Start(t)
		defer app.Stop()

		for _, size := range []int{5 << 20, limit} {
			status, body := postRender(t, app, "", paddedPNG(size))
			qt.Assert(t, qt.Equals(status, fasthttp.StatusOK), qt.Commentf("%d bytes: %s", size, body))
			qt.Assert(t, qt.Equals(len(decodeRendered(t, body).Pages), 1))
		}
	})

	t.Run("one byte over the cap is refused 413", func(t *testing.T) {
		rnd := &fakeRenderer{pages: &render.Pages{PageCount: 1}}
		app := renderApp(t, rnd, map[string]string{"INPUT_MAX_BYTES": fmt.Sprint(limit)}, nil)
		app.Start(t)
		defer app.Stop()

		status, _ := postRender(t, app, "", paddedPNG(limit+1))
		qt.Assert(t, qt.Equals(status, fasthttp.StatusRequestEntityTooLarge))
		qt.Assert(t, qt.Equals(rnd.pagesCalls, 0)) // refused before anything is parsed
	})

	t.Run("a small cap holds on a small body", func(t *testing.T) {
		rnd := &fakeRenderer{pages: &render.Pages{PageCount: 1}}
		app := renderApp(t, rnd, map[string]string{"INPUT_MAX_BYTES": "1000"}, nil)
		app.Start(t)
		defer app.Stop()

		status, _ := postRender(t, app, "", paddedPNG(1001))
		qt.Assert(t, qt.Equals(status, fasthttp.StatusRequestEntityTooLarge))
		qt.Assert(t, qt.Equals(rnd.pagesCalls, 0))
	})
}

// The gate is the same as every /api/v1 route: no token is 401, a token without
// preview:read is 403 with the authz.denied security event, and a granted call
// emits none.
func TestRenderGate(t *testing.T) {
	rnd := &fakeRenderer{pages: &render.Pages{PageCount: 1}}
	sink := &capturingSink{}
	app := renderApp(t, rnd, nil, sink)
	app.Start(t)
	defer app.Stop()

	tc := app.TestClient()

	resp, err := tc.Post("/api/v1/renders", samplePNG(4, 4))
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(resp.StatusCode(), fasthttp.StatusUnauthorized))
	fasthttp.ReleaseResponse(resp)

	resp, err = tc.Post("/api/v1/renders", samplePNG(4, 4),
		tc.WithHeader(hdrScopes, "documents:read"), tc.WithHeader("X-Test-Sub", "svc:caller"))
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(resp.StatusCode(), fasthttp.StatusForbidden))
	fasthttp.ReleaseResponse(resp)

	qt.Assert(t, qt.Equals(len(sink.events), 1))
	ev := sink.events[0]
	qt.Assert(t, qt.Equals(ev.EventType, secevents.EventAuthZDenied))
	qt.Assert(t, qt.IsTrue(ev.Actor != nil))
	qt.Assert(t, qt.Equals(ev.Actor.ID, "svc:caller"))
	qt.Assert(t, qt.Equals(ev.Attributes[secevents.AttrRequiredScope], "preview:read"))
	qt.Assert(t, qt.Equals(rnd.pagesCalls, 0)) // neither refused call reached the engine

	// Granted: no subject token (no Authorization header) and no document source.
	status, _ := postRender(t, app, "", samplePNG(4, 4))
	qt.Assert(t, qt.Equals(status, fasthttp.StatusOK))
	qt.Assert(t, qt.Equals(rnd.pagesCalls, 1))
	qt.Assert(t, qt.Equals(len(sink.events), 1))
}

// A query value outside its bound is 400 err:preview:invalid and never reaches the
// engine; the values at the bounds are accepted, and the defaults are the contract's.
func TestRenderQueryBounds(t *testing.T) {
	rnd := &fakeRenderer{pages: &render.Pages{PageCount: 1}}
	app := renderApp(t, rnd, nil, nil) // RENDER_MAX_WIDTH defaults to 2048
	app.Start(t)
	defer app.Stop()

	for _, bad := range []string{
		"?from=0", "?from=-1", "?from=abc", "?from=1.5",
		"?count=0", "?count=11", "?count=-3", "?count=many",
		"?format=gif", "?format=webp", "?format=jpg",
		"?maxWidth=0", "?maxWidth=-1", "?maxWidth=2049", "?maxWidth=wide",
	} {
		status, body := postRender(t, app, bad, samplePNG(4, 4))
		qt.Assert(t, qt.Equals(status, fasthttp.StatusBadRequest), qt.Commentf("%s: %s", bad, body))
		qt.Assert(t, qt.IsTrue(strings.Contains(string(body), "err:preview:invalid")), qt.Commentf("%s: %s", bad, body))
	}
	qt.Assert(t, qt.Equals(rnd.pagesCalls, 0))

	for _, good := range []struct {
		query              string
		first, count, wide int
		format             string
	}{
		{"", 0, 4, 2048, "png"}, // the defaults
		{"?from=1&count=1&maxWidth=1&format=png", 0, 1, 1, "png"},
		{"?from=7&count=10&maxWidth=2048&format=jpeg", 6, 10, 2048, "jpeg"},
	} {
		status, body := postRender(t, app, good.query, samplePNG(4, 4))
		qt.Assert(t, qt.Equals(status, fasthttp.StatusOK), qt.Commentf("%s: %s", good.query, body))
		qt.Assert(t, qt.Equals(rnd.lastFirst, good.first), qt.Commentf(good.query))
		qt.Assert(t, qt.Equals(rnd.lastCount, good.count), qt.Commentf(good.query))
		qt.Assert(t, qt.Equals(rnd.lastOpt.MaxWidth, good.wide), qt.Commentf(good.query))
		qt.Assert(t, qt.Equals(rnd.lastOpt.Format, good.format), qt.Commentf(good.query))
	}
}

// The width bound follows the configured RENDER_MAX_WIDTH: above it is 400, and it
// is the default when maxWidth is not asked.
func TestRenderMaxWidthFollowsConfiguration(t *testing.T) {
	rnd := &fakeRenderer{pages: &render.Pages{PageCount: 1}}
	app := renderApp(t, rnd, map[string]string{"RENDER_MAX_WIDTH": "1000"}, nil)
	app.Start(t)
	defer app.Stop()

	status, _ := postRender(t, app, "?maxWidth=1001", samplePNG(4, 4))
	qt.Assert(t, qt.Equals(status, fasthttp.StatusBadRequest))

	status, _ = postRender(t, app, "?maxWidth=1000", samplePNG(4, 4))
	qt.Assert(t, qt.Equals(status, fasthttp.StatusOK))

	status, _ = postRender(t, app, "", samplePNG(4, 4))
	qt.Assert(t, qt.Equals(status, fasthttp.StatusOK))
	qt.Assert(t, qt.Equals(rnd.lastOpt.MaxWidth, 1000))
}

// An engine failure never shows its own words to the caller: a render fault is a
// bare 500 and an unreachable converter a 502, neither carrying the error text.
func TestRenderEngineErrorsStayInside(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		status int
	}{
		{"render fault", errors.New("wasm trap at offset 0xdeadbeef: secret engine internals"), fasthttp.StatusInternalServerError},
		{"converter unreachable", errors.Join(render.ErrUpstreamUnavailable, errors.New("dial tcp 10.0.0.9: secret converter host")), fasthttp.StatusBadGateway},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := renderApp(t, &fakeRenderer{pagesErr: tc.err}, nil, nil)
			app.Start(t)
			defer app.Stop()

			status, body := postRender(t, app, "", samplePNG(4, 4))
			qt.Assert(t, qt.Equals(status, tc.status))
			qt.Assert(t, qt.IsFalse(strings.Contains(string(body), "secret")), qt.Commentf(string(body)))
		})
	}
}

// A saturated renderer is a 503 "try again" (it says nothing about the file), on the
// by-value route and on the by-reference page route alike, with no engine text.
func TestRenderBusyIs503(t *testing.T) {
	app := renderApp(t, &fakeRenderer{pagesErr: errors.Join(render.ErrBusy, errors.New("secret pool detail"))}, nil, nil)
	app.Start(t)
	defer app.Stop()

	status, body := postRender(t, app, "", samplePNG(4, 4))
	qt.Assert(t, qt.Equals(status, fasthttp.StatusServiceUnavailable))
	qt.Assert(t, qt.IsTrue(strings.Contains(string(body), "err:preview:busy")), qt.Commentf(string(body)))
	qt.Assert(t, qt.IsFalse(strings.Contains(string(body), "secret")))
}

// A renderer's typed outcome that is not a failure (too many pages, too large) is
// the same typed not-renderable answer the manifest gives, with the sniffed type.
func TestRenderTypedOutcomesMapToNotRenderable(t *testing.T) {
	for _, tc := range []struct {
		err    error
		reason string
	}{
		{render.ErrTooManyPages, "too_many_pages"},
		{render.ErrTooLarge, "too_large"},
		{render.ErrUnsupportedFormat, "unsupported_format"},
		{render.ErrRenderTimeout, "render_timeout"}, // stopped past the timeout: too heavy to preview
	} {
		app := renderApp(t, &fakeRenderer{pagesErr: tc.err}, nil, nil)
		app.Start(t)

		status, body := postRender(t, app, "", samplePNG(4, 4))
		app.Stop()

		qt.Assert(t, qt.Equals(status, fasthttp.StatusOK))
		nr := decodeNotRenderable(t, body)
		qt.Assert(t, qt.IsFalse(nr.Renderable))
		qt.Assert(t, qt.Equals(nr.Reason, tc.reason))
		qt.Assert(t, qt.Equals(nr.Mime, "image/png"))
	}
}
