package routes

import (
	"errors"

	"azugo.io/azugo"
	"go.uber.org/zap"

	"github.com/go-make-bytes/previewbyte/render"
	"github.com/go-make-bytes/previewbyte/sheet"
)

// The query bounds of the sheet route.
const (
	sheetDefaultCount    = 200
	sheetMaxCount        = 500
	sheetDefaultMaxBytes = 256 << 10
	sheetMinMaxBytes     = 4 << 10
	sheetMaxMaxBytes     = 1 << 20
)

// readSheet answers the sheets of the workbook in the request body and a window of
// rows of one of them, as text. Like the render route it takes the bytes from the
// caller and reads no document source.
//
// @operationId ReadSheet
// @title Read rows of a workbook sent by value
// @description Answers the sheets of the workbook in the request body and a window of rows of one sheet, or a typed not-readable result.
// @param sheet query int false "One-based number of the sheet (default 1)"
// @param from query int false "One-based number of the first row (default 1)"
// @param count query int false "Most rows with something in them, 1 to 500 (default 200)"
// @param maxBytes query int false "Most bytes of the answer, 4096 to 1048576 (default 262144)"
// @accept application/octet-stream
// @success 200 Answer Answer "The sheets and rows, or a not-readable result"
// @failure 400 string string "A query value is not valid"
// @failure 401 {empty} "Unauthorized"
// @failure 403 {empty} "Forbidden"
// @failure 413 string string "The file is above the input size cap"
// @failure 503 string string "Too many readings at once"
// @resource Preview
// @route /api/v1/sheets [post].
func (r *router) readSheet(ctx *azugo.Context) {
	var q sheet.Query
	if !r.queryInt(ctx, "sheet", 1, 1, 1<<30, &q.Sheet) ||
		!r.queryInt(ctx, "from", 1, 1, 1<<30, &q.From) ||
		!r.queryInt(ctx, "count", sheetDefaultCount, 1, sheetMaxCount, &q.Count) ||
		!r.queryInt(ctx, "maxBytes", sheetDefaultMaxBytes, sheetMinMaxBytes, sheetMaxMaxBytes, &q.MaxBytes) {
		return
	}

	// The slot comes before the body, so no more files are held than are read.
	release, err := r.Sheets().Acquire()
	if err != nil {
		r.busy(ctx, err)

		return
	}
	defer release()

	ctx.SetMaxBodySize(int(r.Config().InputMaxBytes))
	content, err := ctx.Body.Bytes()
	if err != nil {
		ctx.Error(err)

		return
	}

	out, err := r.Sheets().Read(content, q)

	// The rows are a person's paper: nothing between here and the caller may keep them.
	ctx.Header.Set("Cache-Control", "no-store")

	if err != nil {
		// The reader's errors carry nothing of the file.
		if errors.Is(err, sheet.ErrPanic) {
			ctx.Log().Warn("workbook reader panicked", zap.String("reason", sheet.ErrCorrupt.Error()))
		}
		ctx.JSON(NotReadable{Reason: unreadableReason(err), Mime: sheetMime(content)})

		return
	}

	ctx.ContentType("application/json; charset=utf-8")
	ctx.Raw(out)
}

// unreadableReason is the word a caller gets for a reading that gave no answer.
func unreadableReason(err error) string {
	for _, known := range []error{sheet.ErrUnsupportedFormat, sheet.ErrEncrypted, sheet.ErrTooLarge} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}

	return sheet.ErrCorrupt.Error()
}

// sheetMime is the sniffed type of a file that was not read. An archive with too
// many parts is not listed to find out which kind it is.
func sheetMime(content []byte) string {
	if sheet.TooManyParts(content) {
		return "application/zip"
	}

	return render.Sniff(content)
}
