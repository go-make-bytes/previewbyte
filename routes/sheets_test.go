package routes

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	api "github.com/go-make-bytes/previewbyte"
	"github.com/go-make-bytes/previewbyte/sheet"

	"azugo.io/azugo"
	"github.com/go-quicktest/qt"
	"github.com/valyala/fasthttp"
	"github.com/xuri/excelize/v2"
)

func sheetApp(t testing.TB, env map[string]string) (*api.App, *azugo.TestApp) {
	t.Helper()
	for k, v := range env {
		t.Setenv(k, v)
	}
	app := api.TestApp(t)
	qt.Assert(t, qt.IsNil(Init(app)))

	return app, azugo.NewTestApp(app.App)
}

func postSheet(t testing.TB, app *azugo.TestApp, query, scopes string, body []byte) (int, string, []byte) {
	t.Helper()

	tc := app.TestClient()
	var opts []azugo.TestClientOption
	if scopes != "" {
		opts = append(opts, tc.WithHeader(hdrScopes, scopes))
	}
	resp, err := tc.Post("/api/v1/sheets"+query, body, opts...)
	qt.Assert(t, qt.IsNil(err))
	defer fasthttp.ReleaseResponse(resp)

	out, err := resp.BodyUncompressed()
	qt.Assert(t, qt.IsNil(err))

	return resp.StatusCode(), string(resp.Header.Peek("Cache-Control")), append([]byte(nil), out...)
}

// inventedBook is a workbook of one sheet with rows rows of a number, a word and
// their formula.
func inventedBook(t testing.TB, rows int, opts ...excelize.Options) []byte {
	t.Helper()
	f := excelize.NewFile()
	defer func() { _ = f.Close() }()
	for r := 1; r <= rows; r++ {
		qt.Assert(t, qt.IsNil(f.SetCellValue("Sheet1", fmt.Sprintf("A%d", r), r)))
		qt.Assert(t, qt.IsNil(f.SetCellValue("Sheet1", fmt.Sprintf("B%d", r), "word")))
		qt.Assert(t, qt.IsNil(f.SetCellFormula("Sheet1", fmt.Sprintf("C%d", r), fmt.Sprintf("A%d*2", r))))
	}
	var buf bytes.Buffer
	qt.Assert(t, qt.IsNil(f.Write(&buf, opts...)))

	return buf.Bytes()
}

func TestSheetAnswer(t *testing.T) {
	_, app := sheetApp(t, nil)
	app.Start(t)
	defer app.Stop()

	status, cache, body := postSheet(t, app, "", "preview:read", inventedBook(t, 1))
	qt.Assert(t, qt.Equals(status, fasthttp.StatusOK))
	qt.Assert(t, qt.Equals(cache, "no-store"))
	qt.Assert(t, qt.Equals(string(body), `{"readable":true,"sheets":[{"number":1,"name":"Sheet1","hidden":false,"rows":1,"columns":3}],`+
		`"sheet":1,"from":1,"hiddenColumns":[],"rows":[{"number":1,"cells":[{"ref":"A1","text":"1"},{"ref":"B1","text":"word"},{"ref":"C1","text":"","formula":"A1*2","noResult":true}]}],"next":null}`))

	// 450 rows: the default window of 200, read on from "next".
	long := inventedBook(t, 450)
	from, seen := 1, 0
	for from != 0 {
		status, _, body := postSheet(t, app, fmt.Sprintf("?from=%d", from), "preview:read", long)
		qt.Assert(t, qt.Equals(status, fasthttp.StatusOK))
		var a sheet.Answer
		qt.Assert(t, qt.IsNil(json.Unmarshal(body, &a)))
		for _, r := range a.Rows {
			seen++
			qt.Assert(t, qt.Equals(r.Number, seen))
		}
		from = 0
		if a.Next != nil {
			from = *a.Next
		}
	}
	qt.Assert(t, qt.Equals(seen, 450))

	// A sheet past the last.
	status, _, body = postSheet(t, app, "?sheet=4", "preview:read", long)
	qt.Assert(t, qt.Equals(status, fasthttp.StatusOK))
	qt.Assert(t, qt.StringContains(string(body), `"sheet":4,"from":1,"hiddenColumns":[],"rows":[],"next":null`))
}

func TestSheetNotReadable(t *testing.T) {
	_, app := sheetApp(t, map[string]string{"SHEET_MAX_UNPACKED_BYTES": "20000"})
	app.Start(t)
	defer app.Stop()

	const xlsx = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	good := inventedBook(t, 1)
	ole := append([]byte{0xD0, 0xCF, 0x11, 0xE0, 0xA1, 0xB1, 0x1A, 0xE1}, make([]byte, 1024)...)

	for name, c := range map[string]struct {
		body         []byte
		reason, mime string
	}{
		"a PDF":          {pagesPDF(1, 100, 100), "unsupported_format", "application/pdf"},
		"a picture":      {samplePNG(2, 2), "unsupported_format", "image/png"},
		"no bytes":       {[]byte{}, "unsupported_format", "text/plain"},
		"an old .xls":    {ole, "unsupported_format", "application/octet-stream"},
		"a password":     {inventedBook(t, 1, excelize.Options{Password: "invented"}), "encrypted", "application/octet-stream"},
		"a broken one":   {good[:len(good)-30], "corrupt", "application/zip"},
		"past the limit": {inventedBook(t, 500), "too_large", xlsx},
	} {
		t.Run(name, func(t *testing.T) {
			status, cache, body := postSheet(t, app, "", "preview:read", c.body)
			qt.Assert(t, qt.Equals(status, fasthttp.StatusOK))
			qt.Assert(t, qt.Equals(cache, "no-store"))
			var out NotReadable
			qt.Assert(t, qt.IsNil(json.Unmarshal(body, &out)))
			qt.Assert(t, qt.IsFalse(out.Readable))
			qt.Assert(t, qt.Equals(out.Reason, c.reason))
			qt.Assert(t, qt.Equals(out.Mime, c.mime))

			status, _, body = postSheet(t, app, "", "preview:read", good)
			qt.Assert(t, qt.Equals(status, fasthttp.StatusOK))
			qt.Assert(t, qt.StringContains(string(body), `"readable":true`))
		})
	}
}

func TestSheetQueryAndGate(t *testing.T) {
	_, app := sheetApp(t, map[string]string{"INPUT_MAX_BYTES": "20000"})
	app.Start(t)
	defer app.Stop()
	good := inventedBook(t, 1)

	for _, query := range []string{"sheet=0", "sheet=x", "from=0", "count=0", "count=501", "maxBytes=4095", "maxBytes=1048577"} {
		status, _, body := postSheet(t, app, "?"+query, "preview:read", good)
		name, _, _ := strings.Cut(query, "=")
		qt.Check(t, qt.Equals(status, fasthttp.StatusBadRequest), qt.Commentf(query))
		qt.Check(t, qt.StringContains(string(body), "err:preview:invalid"))
		qt.Check(t, qt.StringContains(string(body), "query parameter "+name+" is not valid"))
	}
	for _, query := range []string{"count=1", "count=500", "maxBytes=4096", "maxBytes=1048576"} {
		status, _, _ := postSheet(t, app, "?"+query, "preview:read", good)
		qt.Check(t, qt.Equals(status, fasthttp.StatusOK), qt.Commentf(query))
	}

	status, _, _ := postSheet(t, app, "", "", good)
	qt.Assert(t, qt.Equals(status, fasthttp.StatusUnauthorized))
	status, _, _ = postSheet(t, app, "", "documents:read", good)
	qt.Assert(t, qt.Equals(status, fasthttp.StatusForbidden))
	status, _, _ = postSheet(t, app, "", "preview:read", make([]byte, 20001))
	qt.Assert(t, qt.Equals(status, fasthttp.StatusRequestEntityTooLarge))
}

// While a reading runs long past its time the service is not ready.
func TestSheetStuckIsNotReady(t *testing.T) {
	a := api.TestApp(t)
	a.SetRenderer(realRenderer(t))
	told, hold := make(chan struct{}), make(chan struct{})
	// The reading cannot end while it is being told of, which stands for one that
	// does not come back.
	a.SetSheets(sheet.NewReader(sheet.Config{
		MaxUnpackedBytes: 1 << 20, Slots: 1, Wait: time.Second, Timeout: time.Minute,
		StuckAfter: time.Nanosecond, OnStuck: func() { close(told); <-hold },
	}))
	qt.Assert(t, qt.IsNil(Init(a)))
	app := azugo.NewTestApp(a.App)
	app.Start(t)
	defer app.Stop()

	ready := func() int {
		resp, err := app.TestClient().Get("/readyz")
		qt.Assert(t, qt.IsNil(err))
		defer fasthttp.ReleaseResponse(resp)

		return resp.StatusCode()
	}
	qt.Assert(t, qt.Equals(ready(), fasthttp.StatusOK))

	book := inventedBook(t, 500)
	done := make(chan int)
	go func() {
		status, _, _ := postSheet(t, app, "", "preview:read", book)
		done <- status
	}()
	<-told
	qt.Assert(t, qt.Equals(ready(), fasthttp.StatusServiceUnavailable))
	close(hold)
	qt.Assert(t, qt.Equals(<-done, fasthttp.StatusOK))
	qt.Assert(t, qt.Equals(ready(), fasthttp.StatusOK))
}

// With every slot taken for the whole wait the answer is 503, as for renders.
func TestSheetBusy(t *testing.T) {
	a, app := sheetApp(t, map[string]string{"SHEET_WAIT": "100ms"})
	app.Start(t)
	defer app.Stop()

	release, err := a.Sheets().Acquire()
	qt.Assert(t, qt.IsNil(err))
	status, _, body := postSheet(t, app, "", "preview:read", inventedBook(t, 1))
	qt.Assert(t, qt.Equals(status, fasthttp.StatusServiceUnavailable))
	qt.Assert(t, qt.StringContains(string(body), "err:preview:busy"))

	release()
	status, _, _ = postSheet(t, app, "", "preview:read", inventedBook(t, 1))
	qt.Assert(t, qt.Equals(status, fasthttp.StatusOK))
}
