package routes

import (
	"context"
	"testing"

	"github.com/go-make-bytes/previewbyte/clients"
	"github.com/go-make-bytes/previewbyte/render"

	"azugo.io/azugo"
	"github.com/go-quicktest/qt"
	"github.com/valyala/fasthttp"
)

// keepingRenderer keeps every context it is handed, as an HTTP client may.
type keepingRenderer struct {
	fakeRenderer
	kept []context.Context
}

func (k *keepingRenderer) Inspect(ctx context.Context, in render.Input) (*render.Document, error) {
	k.kept = append(k.kept, ctx)

	return k.fakeRenderer.Inspect(ctx, in)
}

func (k *keepingRenderer) RenderPage(ctx context.Context, in render.Input, page int) (*render.Image, error) {
	k.kept = append(k.kept, ctx)

	return k.fakeRenderer.RenderPage(ctx, in, page)
}

func (k *keepingRenderer) RenderPages(ctx context.Context, in render.Input, first, count int, opt render.PageOptions) (*render.Pages, error) {
	k.kept = append(k.kept, ctx)

	return k.fakeRenderer.RenderPages(ctx, in, first, count, opt)
}

func (k *keepingRenderer) Text(ctx context.Context, in render.Input) ([]string, error) {
	k.kept = append(k.kept, ctx)

	return k.fakeRenderer.Text(ctx, in)
}

// A renderer may keep the context past the request: it is canceled by then and never
// answers with a later request's values.
func TestRendererContextOutlivesRequest(t *testing.T) {
	doer := &fakeDoer{meta: clients.Meta{ID: "doc-1", Mime: "application/pdf", Size: int64(len(pdfBytes))}, content: pdfBytes}
	rnd := &keepingRenderer{fakeRenderer: fakeRenderer{
		doc:   &render.Document{Format: "pdf", PageCount: 1, Pages: []render.PageDim{{Width: 800, Height: 1000}}},
		img:   &render.Image{Bytes: []byte("png"), ContentType: "image/png"},
		text:  []string{"text"},
		pages: &render.Pages{},
	}}

	app := testApp(t, fakeDocs(doer), rnd)

	seen, handled := 0, 0
	app.Get("/later", func(ctx *azugo.Context) {
		ctx.Context().SetUserValue("who", "later")
		handled++
		for _, kept := range rnd.kept {
			if kept.Value("who") == "later" {
				seen++
			}
		}
		ctx.StatusCode(fasthttp.StatusNoContent)
	})
	app.Start(t)
	defer app.Stop()

	tc := app.TestClient()
	headers := []azugo.TestClientOption{tc.WithHeader(hdrScopes, "preview:read"), tc.WithHeader("Authorization", bearer)}
	for _, path := range []string{"/api/v1/previews/doc-1", "/api/v1/previews/doc-1/pages/0", "/api/v1/previews/doc-1/text"} {
		resp, err := tc.Get(path, headers...)
		qt.Assert(t, qt.IsNil(err))
		qt.Assert(t, qt.Equals(resp.StatusCode(), fasthttp.StatusOK), qt.Commentf("%s", path))
		fasthttp.ReleaseResponse(resp)
	}
	status, _ := postRender(t, app, "", pdfBytes)
	qt.Assert(t, qt.Equals(status, fasthttp.StatusOK))
	qt.Assert(t, qt.HasLen(rnd.kept, 4))

	for range 50 {
		resp, err := tc.Get("/later")
		qt.Assert(t, qt.IsNil(err))
		fasthttp.ReleaseResponse(resp)
	}

	qt.Assert(t, qt.Equals(handled, 50))
	qt.Check(t, qt.Equals(seen, 0))
	for i, kept := range rnd.kept {
		qt.Check(t, qt.IsNotNil(kept.Err()), qt.Commentf("context %d", i))
	}
}
