package routes

import (
	"strings"
	"testing"

	"github.com/go-make-bytes/previewbyte/clients"

	"github.com/go-quicktest/qt"
	"github.com/valyala/fasthttp"
)

// savedPage is a web page saved as one file, here under a word processor's name.
var savedPage = []byte("Date: Tue, 1 Jan 2030 10:00:00 +0000 (UTC)\r\n" +
	"MIME-Version: 1.0\r\n" +
	"Content-Type: multipart/related;\r\n boundary=\"----part\"\r\n\r\n" +
	"------part\r\nContent-Type: text/html\r\n\r\n<html><body>a</body></html>\r\n------part--\r\n")

// A saved web page is not previewable by reference: the manifest says so, and no
// page or text of its source is served.
func TestSavedWebPageNotPreviewable(t *testing.T) {
	doer := &fakeDoer{
		meta:    clients.Meta{ID: "doc-1", Mime: "application/msword", Size: int64(len(savedPage))},
		content: savedPage,
	}
	app := testApp(t, fakeDocs(doer), realRenderer(t))
	app.Start(t)
	defer app.Stop()
	tc := app.TestClient()

	get := func(path string) (int, []byte) {
		resp, err := tc.Get(path, tc.WithHeader(hdrScopes, "preview:read"), tc.WithHeader("Authorization", bearer))
		qt.Assert(t, qt.IsNil(err))
		defer fasthttp.ReleaseResponse(resp)

		return resp.StatusCode(), append([]byte(nil), resp.Body()...)
	}

	for _, path := range []string{"/api/v1/previews/doc-1", "/api/v1/previews/doc-1/data-objects/a.doc"} {
		status, body := get(path)
		qt.Assert(t, qt.Equals(status, fasthttp.StatusOK), qt.Commentf("%s", path))
		nr := decodeNotRenderable(t, body)
		qt.Check(t, qt.IsFalse(nr.Renderable), qt.Commentf("%s", path))
		qt.Check(t, qt.Equals(nr.Reason, "unsupported_format"), qt.Commentf("%s", path))
	}

	for _, path := range []string{
		"/api/v1/previews/doc-1/pages/0",
		"/api/v1/previews/doc-1/text",
		"/api/v1/previews/doc-1/data-objects/a.doc/pages/0",
		"/api/v1/previews/doc-1/data-objects/a.doc/text",
	} {
		status, body := get(path)
		qt.Check(t, qt.Equals(status, fasthttp.StatusUnsupportedMediaType), qt.Commentf("%s", path))
		qt.Check(t, qt.IsFalse(strings.Contains(string(body), "MIME-Version")), qt.Commentf("%s", path))
	}
}

// The same holds for a file sent by value.
func TestSavedWebPageNotRenderedByValue(t *testing.T) {
	app := renderApp(t, realRenderer(t), nil, nil)
	app.Start(t)
	defer app.Stop()

	status, body := postRender(t, app, "", savedPage)
	qt.Assert(t, qt.Equals(status, fasthttp.StatusOK))
	nr := decodeNotRenderable(t, body)
	qt.Check(t, qt.IsFalse(nr.Renderable))
	qt.Check(t, qt.Equals(nr.Reason, "unsupported_format"))
}
