package routes

import (
	"bytes"
	"testing"

	"github.com/go-make-bytes/previewbyte/clients"
	"github.com/go-make-bytes/previewbyte/render"

	"github.com/go-quicktest/qt"
	"github.com/valyala/fasthttp"
)

// sourceRoutes are the routes that read a document's bytes from the source: the
// manifest, a page and the text, of a document and of a file inside one.
var sourceRoutes = []struct {
	path     string
	manifest bool
}{
	{"/api/v1/previews/doc-1", true},
	{"/api/v1/previews/doc-1/pages/0", false},
	{"/api/v1/previews/doc-1/text", false},
	{"/api/v1/previews/doc-1/data-objects/a.pdf", true},
	{"/api/v1/previews/doc-1/data-objects/a.pdf/pages/0", false},
	{"/api/v1/previews/doc-1/data-objects/a.pdf/text", false},
}

// getSourceRoutes reads every route over the given source and hands each answer
// to check.
func getSourceRoutes(t *testing.T, doer *fakeDoer, check func(path string, manifest bool, status int, body string)) {
	t.Helper()

	app := testApp(t, fakeDocs(doer), &fakeRenderer{
		doc:  &render.Document{Format: "pdf", PageCount: 1, Pages: []render.PageDim{{Width: 800, Height: 1000}}},
		img:  &render.Image{Bytes: []byte("png"), ContentType: "image/png"},
		text: []string{"text"},
	})
	app.Start(t)
	defer app.Stop()

	tc := app.TestClient()
	for _, r := range sourceRoutes {
		resp, err := tc.Get(r.path, tc.WithHeader(hdrScopes, "preview:read"), tc.WithHeader("Authorization", bearer))
		qt.Assert(t, qt.IsNil(err))
		check(r.path, r.manifest, resp.StatusCode(), string(resp.Body()))
		fasthttp.ReleaseResponse(resp)
	}
}

// pdfOf is a document of n bytes that sniffs as a PDF.
func pdfOf(n int) []byte {
	return append(bytes.Clone(pdfBytes), make([]byte, n-len(pdfBytes))...)
}

// A document larger than a buffered call holds is previewed.
func TestLargeDocumentIsPreviewed(t *testing.T) {
	content := pdfOf(20 << 20)
	doer := &fakeDoer{meta: clients.Meta{ID: "doc-1", Mime: "application/pdf", Size: int64(len(content))}, content: content}

	getSourceRoutes(t, doer, func(path string, _ bool, status int, _ string) {
		qt.Check(t, qt.Equals(status, fasthttp.StatusOK), qt.Commentf("%s", path))
	})
}

// No more than the input cap is read from the source, whatever it sends, and the
// answer says the document is too large. One that declares such a length is not
// read at all.
func TestDocumentOverTheInputCapIsNotReadWhole(t *testing.T) {
	t.Setenv("INPUT_MAX_BYTES", "1024")
	content := pdfOf(1 << 20)

	for undeclared, read := range map[bool]int{false: 0, true: 1025} {
		doer := &fakeDoer{meta: clients.Meta{ID: "doc-1", Mime: "application/pdf", Size: 1000}, content: content, undeclared: undeclared}

		getSourceRoutes(t, doer, func(path string, manifest bool, status int, body string) {
			want := fasthttp.StatusUnsupportedMediaType
			if manifest {
				want = fasthttp.StatusOK
			}
			qt.Check(t, qt.Equals(status, want), qt.Commentf("%s", path))
			qt.Check(t, qt.StringContains(body, "too_large"), qt.Commentf("%s", path))
			qt.Assert(t, qt.IsNotNil(doer.streamed), qt.Commentf("%s: not streamed", path))
			qt.Check(t, qt.Equals(len(content)-doer.streamed.Len(), read), qt.Commentf("%s: bytes read", path))
		})
	}
}

// A document that ends before the length its answer declares is not previewed.
func TestShortenedDocumentIsNotPreviewed(t *testing.T) {
	doer := &fakeDoer{
		meta:     clients.Meta{ID: "doc-1", Mime: "application/pdf", Size: int64(len(pdfBytes))},
		content:  pdfBytes,
		declared: len(pdfBytes) + 1,
	}

	getSourceRoutes(t, doer, func(path string, _ bool, status int, _ string) {
		qt.Check(t, qt.Equals(status, fasthttp.StatusBadGateway), qt.Commentf("%s", path))
	})
}
