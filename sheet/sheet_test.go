package sheet

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/go-quicktest/qt"
	"github.com/xuri/excelize/v2"
)

// Every workbook of these tests is made here, from invented content.

// The time is generous: the race detector slows a reading many times over.
func testReader() *Reader {
	return NewReader(Config{MaxUnpackedBytes: 64 << 20, Slots: 1, Wait: time.Second, Timeout: 2 * time.Minute})
}

var whole = Query{Sheet: 1, From: 1, Count: 500, MaxBytes: 1 << 20}

func book(t testing.TB, build func(f *excelize.File), opts ...excelize.Options) []byte {
	t.Helper()
	f := excelize.NewFile()
	defer func() { _ = f.Close() }()
	build(f)
	var buf bytes.Buffer
	qt.Assert(t, qt.IsNil(f.Write(&buf, opts...)))

	return buf.Bytes()
}

func must(t testing.TB, err error) {
	t.Helper()
	qt.Assert(t, qt.IsNil(err))
}

func read(t testing.TB, data []byte, q Query) Answer {
	t.Helper()
	out, err := testReader().Read(data, q)
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.IsTrue(len(out) <= q.MaxBytes), qt.Commentf("%d bytes of %d", len(out), q.MaxBytes))
	var a Answer
	qt.Assert(t, qt.IsNil(json.Unmarshal(out, &a)))

	return a
}

func cells(a Answer) map[string]Cell {
	m := map[string]Cell{}
	for _, r := range a.Rows {
		for _, c := range r.Cells {
			m[c.Ref] = c
		}
	}

	return m
}

// rezip rewrites a package, replacing or adding the parts given.
func rezip(t testing.TB, data []byte, replace map[string]string) []byte {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	must(t, err)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	done := map[string]bool{}
	add := func(name string, content []byte) {
		w, err := zw.Create(name)
		must(t, err)
		_, err = w.Write(content)
		must(t, err)
		done[name] = true
	}
	for _, f := range zr.File {
		if s, ok := replace[f.Name]; ok {
			add(f.Name, []byte(s))

			continue
		}
		r, err := f.Open()
		must(t, err)
		content, err := io.ReadAll(r)
		must(t, err)
		add(f.Name, content)
	}
	for name, s := range replace {
		if !done[name] {
			add(name, []byte(s))
		}
	}
	must(t, zw.Close())

	return buf.Bytes()
}

const sheetPart = "xl/worksheets/sheet1.xml"

func sheetXML(data string) string {
	return `<?xml version="1.0" encoding="UTF-8"?><worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">` +
		data + `</worksheet>`
}

func rawBook(t testing.TB, sheetData string) []byte {
	t.Helper()

	return rezip(t, book(t, func(*excelize.File) {}), map[string]string{sheetPart: sheetXML(sheetData)})
}

// Values, number formats, dates, percentages, booleans, errors, rich text, shared
// strings, shared formulas, merged cells, a hidden sheet, a chart sheet and a name
// with quotes and Latvian letters.
func TestWhatASheetShows(t *testing.T) {
	const name = `Akts "A" ` + "\u0101\u010d\u0113" + ` o'k`

	data := book(t, func(f *excelize.File) {
		must(t, f.SetSheetName("Sheet1", name))
		style := func(numFmt int, custom string) int {
			s := &excelize.Style{NumFmt: numFmt}
			if custom != "" {
				s.CustomNumFmt = &custom
			}
			id, err := f.NewStyle(s)
			must(t, err)

			return id
		}
		set := func(ref string, v any, styleID int) {
			must(t, f.SetCellValue(name, ref, v))
			if styleID != 0 {
				must(t, f.SetCellStyle(name, ref, ref, styleID))
			}
		}
		set("A1", "Item", 0)
		set("B1", "Item", 0) // the same shared string twice
		set("A2", 10170.0977, style(0, `# ##0.00`))
		set("B2", 0.25, style(9, ""))
		set("C2", 45292, style(14, ""))
		set("D2", true, 0)
		set("E2", false, 0)
		set("F2", 1234567.5, style(0, `# ##0.00`))
		set("G2", 1234.5, style(4, ""))
		set("H2", time.Date(2024, 3, 5, 0, 0, 0, 0, time.UTC), style(0, "dd.mm.yyyy"))
		must(t, f.SetCellRichText(name, "A3", []excelize.RichTextRun{{Text: "bold ", Font: &excelize.Font{Bold: true}}, {Text: "plain"}}))
		for i := range 4 {
			set(fmt.Sprintf("A%d", 4+i), i+1, 0)
			set(fmt.Sprintf("B%d", 4+i), (i+1)*2, 0)
		}
		shared, ref := excelize.STCellFormulaTypeShared, "C4:C7"
		must(t, f.SetCellFormula(name, "C4", `A4*$B$4+SUM(A$4:A4)&"A1"`, excelize.FormulaOpts{Type: &shared, Ref: &ref}))
		must(t, f.SetCellFormula(name, "D4", "SUM(C4:C7)"))
		set("A9", "merged", 0)
		must(t, f.MergeCell(name, "A9", "C10"))
		set("E20", "", 0) // an empty string holds nothing
		must(t, f.SetCellStyle(name, "Z30", "Z30", style(4, "")))

		_, err := f.NewSheet("Hidden")
		must(t, err)
		must(t, f.SetCellValue("Hidden", "B3", "unseen"))
		must(t, f.SetSheetVisible("Hidden", false))
		must(t, f.AddChartSheet("Chart", &excelize.Chart{Type: excelize.Col, Series: []excelize.ChartSeries{{Values: "Hidden!$B$3"}}}))
	})

	a := read(t, data, whole)
	qt.Assert(t, qt.DeepEquals(a.Sheets, []Info{
		{Number: 1, Name: name, Rows: 9, Columns: 8},
		{Number: 2, Name: "Hidden", Hidden: true, Rows: 3, Columns: 2},
		{Number: 3, Name: "Chart"},
	}))
	qt.Assert(t, qt.IsNil(a.Next))

	got := cells(a)
	for ref, want := range map[string]Cell{
		"A1": {Text: "Item"},
		"B1": {Text: "Item"},
		"A2": {Text: "10 170.10", Value: "10170.0977"},
		"B2": {Text: "25%", Value: "0.25"},
		"C2": {Text: "2024-01-01", Value: "45292"},
		"D2": {Text: "TRUE", Value: "1"},
		"E2": {Text: "FALSE", Value: "0"},
		"F2": {Text: "1234 567.50", Value: "1234567.5"},
		"G2": {Text: "1,234.50", Value: "1234.5"},
		"H2": {Text: "05.03.2024", Value: "45356"},
		"A3": {Text: "bold plain"},
		"C4": {Text: "", Formula: `A4*$B$4+SUM(A$4:A4)&"A1"`, NoResult: true},
		"C5": {Text: "", Formula: `A5*$B$4+SUM(A$4:A5)&"A1"`, NoResult: true},
		"C7": {Text: "", Formula: `A7*$B$4+SUM(A$4:A7)&"A1"`, NoResult: true},
		"D4": {Text: "", Formula: "SUM(C4:C7)", NoResult: true},
		"A9": {Text: "merged"},
	} {
		want.Ref = ref
		qt.Check(t, qt.Equals(got[ref], want), qt.Commentf(ref))
	}
	for _, ref := range []string{"B9", "C10", "E20", "Z30"} {
		_, ok := got[ref]
		qt.Check(t, qt.IsFalse(ok), qt.Commentf(ref))
	}

	hidden := read(t, data, Query{Sheet: 2, From: 1, Count: 500, MaxBytes: 1 << 20})
	qt.Assert(t, qt.DeepEquals(hidden.Rows, []Row{{Number: 3, Cells: []Cell{{Ref: "B3", Text: "unseen"}}}}))

	for _, n := range []int{3, 4} { // the chart sheet, and one past the last
		none := read(t, data, Query{Sheet: n, From: 1, Count: 500, MaxBytes: 1 << 20})
		qt.Check(t, qt.HasLen(none.Rows, 0))
		qt.Check(t, qt.IsNil(none.Next))
		qt.Check(t, qt.HasLen(none.Sheets, 3))
	}
}

// Stored forms the library does not write: an error, a formula's string, an inline
// string, a covered cell with a value of its own, cells and rows without
// references, and a declared range of a million rows.
func TestStoredForms(t *testing.T) {
	a := read(t, rawBook(t, `<dimension ref="A1:XFD1048576"/><sheetData>`+
		`<row r="1"><c r="A1" t="e"><f>1/0</f><v>#DIV/0!</v></c><c r="B1" t="str"><f>"a"&amp;"b"</f><v>ab</v></c>`+
		`<c r="C1" t="inlineStr"><is><r><t>in </t></r><r><t>line</t></r><rPh sb="0" eb="1"><t>no</t></rPh></is></c></row>`+
		`<row><c><v>7</v></c><c><v>8</v></c><c><v>0.30000000000000004</v></c>`+
		`<c t="inlineStr"><is><t>a_x000D_b_x005F_x0041_</t></is></c></row>`+
		`<row r="1000000"><c r="A1000000" s="0"/></row>`+
		`</sheetData><extLst><ext><row r="1"/><c r="A1"/></ext></extLst><mergeCells count="1"><mergeCell ref="A2:B2"/></mergeCells>`), whole)

	qt.Assert(t, qt.Equals(a.Sheets[0].Rows, 2))
	qt.Assert(t, qt.Equals(a.Sheets[0].Columns, 4))
	qt.Assert(t, qt.DeepEquals(a.Rows, []Row{
		{Number: 1, Cells: []Cell{
			{Ref: "A1", Text: "#DIV/0!", Formula: "1/0"},
			{Ref: "B1", Text: "ab", Formula: `"a"&"b"`},
			{Ref: "C1", Text: "in line"},
		}},
		{Number: 2, Cells: []Cell{
			{Ref: "A2", Text: "7"},
			{Ref: "B2", Text: "8", Hidden: true},
			{Ref: "C2", Text: "0.3", Value: "0.30000000000000004"},
			{Ref: "D2", Text: "a\rb_x0041_"},
		}},
	}))
}

func TestShiftFormula(t *testing.T) {
	for _, c := range []struct {
		in, want   string
		dRow, dCol int
	}{
		{"A1+B2", "B3+C4", 2, 1},
		{"$A1+A$1+$A$1", "$A3+B$1+$A$1", 2, 1},
		{`IF(A1="A1",'My A1'!B2,LOG10(C3))`, `IF(A2="A1",'My A1'!B3,LOG10(C4))`, 1, 0},
		{"SUM(A:B)+SUM(2:$3)", "SUM(B:C)+SUM(3:$3)", 1, 1},
		{"Sheet1!A1:B2", "Sheet1!B2:C3", 1, 1},
		{"Table1[[#This Row],[A1]]*2", "Table1[[#This Row],[A1]]*2", 5, 5},
		{"XFD1", "#REF!", 0, 1},
		{"\u0101BC+A1", "\u0101BC+A2", 1, 0},
	} {
		qt.Check(t, qt.Equals(shiftFormula(c.in, c.dRow, c.dCol), c.want), qt.Commentf(c.in))
	}
}

// Walking a sheet with small limits gives every cell once and misses none.
func TestWalkToTheEnd(t *testing.T) {
	data := book(t, func(f *excelize.File) {
		shared, ref := excelize.STCellFormulaTypeShared, "C1:C450"
		for r := 1; r <= 450; r++ {
			if r%37 == 0 {
				continue // a gap in the rows
			}
			must(t, f.SetCellValue("Sheet1", fmt.Sprintf("A%d", r), r))
			must(t, f.SetCellValue("Sheet1", fmt.Sprintf("B%d", r), strings.Repeat("\u0101<\"", r%90)+fmt.Sprint(r%5)))
		}
		must(t, f.SetCellFormula("Sheet1", "C1", "A1*2", excelize.FormulaOpts{Type: &shared, Ref: &ref}))
	})

	all := read(t, data, whole)
	qt.Assert(t, qt.HasLen(all.Rows, 450))
	qt.Assert(t, qt.IsNil(all.Next))

	for _, q := range []Query{
		{Count: 500, MaxBytes: 4096},
		{Count: 7, MaxBytes: 1 << 20},
		{Count: 200, MaxBytes: 1 << 20},
		{Count: 500, MaxBytes: 9999},
		{Count: 3, MaxBytes: 4096},
	} {
		q.Sheet, q.From = 1, 1
		var rows []Row
		for calls := 0; ; calls++ {
			qt.Assert(t, qt.IsTrue(calls < 1000))
			a := read(t, data, q)
			qt.Assert(t, qt.IsTrue(len(a.Rows) > 0 && len(a.Rows) <= q.Count))
			rows = append(rows, a.Rows...)
			if a.Next == nil {
				break
			}
			qt.Assert(t, qt.IsTrue(*a.Next > a.Rows[len(a.Rows)-1].Number))
			q.From = *a.Next
		}
		qt.Assert(t, qt.DeepEquals(rows, all.Rows), qt.Commentf("%+v", q))
	}
}

// Cells of 1,000 and 1,001 characters; a row wider than the answer; one cell wider
// than the answer.
func TestCuts(t *testing.T) {
	long := strings.Repeat("\u0101", 1000)
	data := book(t, func(f *excelize.File) {
		must(t, f.SetCellValue("Sheet1", "A1", long))
		must(t, f.SetCellValue("Sheet1", "B1", long+"z"))
		for c := 1; c <= 300; c++ {
			ref, err := excelize.CoordinatesToCellName(c, 2)
			must(t, err)
			must(t, f.SetCellValue("Sheet1", ref, "wide row cell"))
		}
		must(t, f.SetCellValue("Sheet1", "A3", "after"))
		must(t, f.SetCellValue("Sheet1", "A4", strings.Repeat("\U0001F600", 1000)))
	})

	a := read(t, data, whole)
	got := cells(a)
	qt.Assert(t, qt.Equals(got["A1"], Cell{Ref: "A1", Text: long}))
	qt.Assert(t, qt.Equals(got["B1"], Cell{Ref: "B1", Text: long, Cut: true}))

	wide := read(t, data, Query{Sheet: 1, From: 2, Count: 500, MaxBytes: 4096})
	qt.Assert(t, qt.HasLen(wide.Rows, 1))
	qt.Assert(t, qt.IsTrue(wide.Rows[0].Cut))
	qt.Assert(t, qt.IsTrue(len(wide.Rows[0].Cells) > 50 && len(wide.Rows[0].Cells) < 300))
	qt.Assert(t, qt.Equals(*wide.Next, 3))

	one := read(t, data, Query{Sheet: 1, From: 4, Count: 500, MaxBytes: 4096})
	qt.Assert(t, qt.HasLen(one.Rows, 1))
	qt.Assert(t, qt.IsTrue(one.Rows[0].Cut))
	qt.Assert(t, qt.HasLen(one.Rows[0].Cells, 1))
	qt.Assert(t, qt.IsTrue(one.Rows[0].Cells[0].Cut))
	qt.Assert(t, qt.IsTrue(utf8.RuneCountInString(one.Rows[0].Cells[0].Text) > 0))

	// A row that does not fit after others waits for the next call.
	first := read(t, data, Query{Sheet: 1, From: 1, Count: 500, MaxBytes: 8192})
	qt.Assert(t, qt.HasLen(first.Rows, 1))
	qt.Assert(t, qt.IsFalse(first.Rows[0].Cut))
	qt.Assert(t, qt.Equals(*first.Next, 2))
}

func TestWhatIsNotReadable(t *testing.T) {
	good := book(t, func(f *excelize.File) { must(t, f.SetCellValue("Sheet1", "A1", "x")) })
	ole := append(slices.Clone(oleMagic), make([]byte, 2000)...)

	var plain bytes.Buffer
	zw := zip.NewWriter(&plain)
	_, err := zw.Create("word/document.xml")
	must(t, err)
	must(t, zw.Close())

	deep := rawBook(t, strings.Repeat("<a>", 1000)+strings.Repeat("</a>", 1000))

	for name, c := range map[string]struct {
		data []byte
		want error
	}{
		"nothing":                  {nil, ErrUnsupportedFormat},
		"a PDF":                    {[]byte("%PDF-1.4\n"), ErrUnsupportedFormat},
		"another zip":              {plain.Bytes(), ErrUnsupportedFormat},
		"an old .xls":              {ole, ErrUnsupportedFormat},
		"a password":               {book(t, func(*excelize.File) {}, excelize.Options{Password: "invented"}), ErrEncrypted},
		"cut short":                {good[:len(good)/2], ErrCorrupt},
		"not XML":                  {rezip(t, good, map[string]string{sheetPart: "<worksheet><sheetData>"}), ErrCorrupt},
		"a doctype":                {rezip(t, good, map[string]string{sheetPart: "<!DOCTYPE x><worksheet/>"}), ErrCorrupt},
		"rows out of order":        {rawBook(t, `<sheetData><row r="2"/><row r="1"/></sheetData>`), ErrCorrupt},
		"a cell past the last":     {rawBook(t, `<sheetData><row r="1"><c r="XFE1"/></row></sheetData>`), ErrCorrupt},
		"an unknown shared string": {rawBook(t, `<sheetData><row r="1"><c r="A1" t="s"><v>99</v></c></row></sheetData>`), ErrCorrupt},
		"deep nesting":             {deep, ErrCorrupt},
		"a huge tag":               {rawBook(t, "<a"+strings.Repeat(` b=">"`, 20000)+"/>"), ErrTooLarge},
		"a huge text":              {rawBook(t, "<a>"+strings.Repeat("y", 2<<20)+"</a>"), ErrTooLarge},
	} {
		t.Run(name, func(t *testing.T) {
			r := testReader()
			out, err := r.Read(c.data, whole)
			qt.Assert(t, qt.ErrorIs(err, c.want))
			qt.Assert(t, qt.IsNil(out))
			_, err = r.Read(good, whole)
			qt.Assert(t, qt.IsNil(err))
		})
	}
}

// lying adds a part that declares fewer bytes than it unpacks to.
func lying(t testing.TB, data []byte, name string, content []byte, declared uint64) []byte {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	must(t, err)
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range zr.File {
		if f.Name != name {
			must(t, zw.Copy(f))
		}
	}
	var packed bytes.Buffer
	fw, err := flate.NewWriter(&packed, flate.BestCompression)
	must(t, err)
	_, err = fw.Write(content)
	must(t, err)
	must(t, fw.Close())
	w, err := zw.CreateRaw(&zip.FileHeader{
		Name: name, Method: zip.Deflate, CRC32: crc32.ChecksumIEEE(content),
		CompressedSize64: uint64(packed.Len()), UncompressedSize64: declared,
	})
	must(t, err)
	_, err = w.Write(packed.Bytes())
	must(t, err)
	must(t, zw.Close())

	return buf.Bytes()
}

func TestUnpackedSize(t *testing.T) {
	good := book(t, func(*excelize.File) {})
	// Many short text runs, so that only the total is large.
	big := []byte(sheetXML(strings.Repeat("<a>"+strings.Repeat("y", 1000)+"</a>", 4000)))
	r := NewReader(Config{MaxUnpackedBytes: 1 << 20, Slots: 1, Timeout: 20 * time.Second})

	_, err := r.Read(good, whole)
	qt.Assert(t, qt.IsNil(err))

	_, err = r.Read(rezip(t, good, map[string]string{sheetPart: string(big)}), whole)
	qt.Assert(t, qt.ErrorIs(err, ErrTooLarge))

	// A part that is never read counts by what it declares.
	_, err = r.Read(rezip(t, good, map[string]string{"xl/media/image1.png": string(big)}), whole)
	qt.Assert(t, qt.ErrorIs(err, ErrTooLarge))

	// The declared size is not trusted: the bytes are counted as they come out.
	_, err = r.Read(lying(t, good, sheetPart, big, 100), whole)
	qt.Assert(t, qt.ErrorIs(err, ErrTooLarge))

	// A size that is merely wrong, inside the limit.
	_, err = testReader().Read(lying(t, good, sheetPart, big, 100), whole)
	qt.Assert(t, qt.ErrorIs(err, ErrCorrupt))
}

func TestParts(t *testing.T) {
	good := book(t, func(*excelize.File) {})
	more := map[string]string{}
	for i := range maxParts {
		more[fmt.Sprintf("x/%d", i)] = ""
	}
	data := rezip(t, good, more)
	qt.Assert(t, qt.IsTrue(TooManyParts(data)))
	_, err := testReader().Read(data, whole)
	qt.Assert(t, qt.ErrorIs(err, ErrTooLarge))
}

// A reading that outlives its time stops by itself.
func TestTime(t *testing.T) {
	data := book(t, func(f *excelize.File) {
		for r := 1; r <= 3000; r++ {
			must(t, f.SetSheetRow("Sheet1", fmt.Sprintf("A%d", r), &[]any{r, r, r, r, r}))
		}
	})
	r := NewReader(Config{MaxUnpackedBytes: 64 << 20, Slots: 1, Timeout: time.Millisecond})
	start := time.Now()
	_, err := r.Read(data, whole)
	qt.Assert(t, qt.ErrorIs(err, ErrTooLarge))
	qt.Assert(t, qt.IsTrue(time.Since(start) < 2*time.Second))
}

func TestSlots(t *testing.T) {
	r := NewReader(Config{Slots: 1, Wait: 50 * time.Millisecond, Timeout: time.Hour})
	release, err := r.Acquire()
	qt.Assert(t, qt.IsNil(err))
	start := time.Now()
	_, err = r.Acquire()
	qt.Assert(t, qt.ErrorIs(err, ErrBusy))
	qt.Assert(t, qt.IsTrue(time.Since(start) >= 50*time.Millisecond))
	release()
	release, err = r.Acquire()
	qt.Assert(t, qt.IsNil(err))
	release()
}

func TestPanicIsCorrupt(t *testing.T) {
	r := testReader()
	r.testHook = func() { panic("a cell of the file") }
	out, err := r.Read(book(t, func(*excelize.File) {}), whole)
	qt.Assert(t, qt.ErrorIs(err, ErrPanic))
	qt.Assert(t, qt.ErrorIs(err, ErrCorrupt))
	qt.Assert(t, qt.IsNil(out))
	qt.Assert(t, qt.IsFalse(strings.Contains(err.Error(), "a cell of the file")))

	r.testHook = nil
	_, err = r.Read(book(t, func(*excelize.File) {}), whole)
	qt.Assert(t, qt.IsNil(err))
}

// No reading writes a file, however large its parts: the service's filesystem is
// read-only but for a small scratch mount.
func TestNoTemporaryFiles(t *testing.T) {
	data := book(t, func(f *excelize.File) {
		// More than 16 MiB of shared strings and of sheet, where the library's own
		// reading of a workbook would turn to files.
		for r := 1; r <= 600; r++ {
			must(t, f.SetCellValue("Sheet1", fmt.Sprintf("A%d", r), fmt.Sprint(r, strings.Repeat("s", 30_000))))
		}
		id, err := f.NewStyle(&excelize.Style{NumFmt: 4})
		must(t, err)
		must(t, f.SetCellValue("Sheet1", "B1", 1.5))
		must(t, f.SetCellStyle("Sheet1", "B1", "B1", id))
	})
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	qt.Assert(t, qt.Equals(os.TempDir(), dir))
	// A scratch directory that cannot be written to would hide nothing; an empty
	// one afterwards, with a modification time unchanged, shows nothing was made.
	before, err := os.Stat(dir)
	must(t, err)
	time.Sleep(20 * time.Millisecond)

	read(t, data, whole)

	after, err := os.Stat(dir)
	must(t, err)
	qt.Assert(t, qt.Equals(after.ModTime(), before.ModTime()))
}

// The errors of a reading are the package's own words, whatever the file says.
func TestErrorsCarryNothing(t *testing.T) {
	_, err := testReader().Read(rawBook(t, `<sheetData><row r="secret"/></sheetData>`), whole)
	qt.Assert(t, qt.IsTrue(errors.Is(err, ErrCorrupt)))
	qt.Assert(t, qt.Equals(err.Error(), "corrupt"))
}

const fuzzMaxBytes = 1 << 18

var notFinite = []string{"NaN", "nan", "Inf", "-Inf", "+Inf", "Infinity", "1e999"}

// fractionBook holds value in a cell with a fraction format.
func fractionBook(t testing.TB, value string) []byte {
	return rezip(t, rawBook(t, ""), map[string]string{
		"xl/styles.xml": styled("# ?/?"),
		sheetPart:       sheetXML(`<sheetData><row><c><v>` + value + `</v></c></row></sheetData>`),
	})
}

// Each such value and then a good workbook: both are answered.
func TestNotFiniteThenGood(t *testing.T) {
	r := testReader()
	for _, value := range notFinite {
		out, err := r.Read(fractionBook(t, value), whole)
		qt.Assert(t, qt.IsNil(err))
		qt.Assert(t, qt.StringContains(string(out), `"text":"`+value+`"`))
		_, err = r.Read(fractionBook(t, "1.5"), whole)
		qt.Assert(t, qt.IsNil(err))
	}
}

func fuzzReader() *Reader {
	return NewReader(Config{MaxUnpackedBytes: 4 << 20, Slots: 1, Timeout: 2 * time.Second})
}

// checkRead holds what must be true of any bytes: no panic, and an answer that is
// within its limit and is JSON, or one of the package's errors.
func checkRead(t *testing.T, data []byte, q Query) {
	t.Helper()
	out, err := fuzzReader().Read(data, q)
	if errors.Is(err, ErrPanic) {
		t.Fatal("the reader panicked")
	}
	if err == nil && (len(out) > q.MaxBytes || !json.Valid(out)) {
		t.Fatalf("a bad answer of %d bytes", len(out))
	}
}

func fuzzSeed(f *testing.F) []byte {
	return book(f, func(x *excelize.File) {
		shared, ref := excelize.STCellFormulaTypeShared, "B1:B3"
		id, err := x.NewStyle(&excelize.Style{NumFmt: 14})
		must(f, err)
		must(f, x.SetCellValue("Sheet1", "A1", "text"))
		must(f, x.SetCellValue("Sheet1", "A2", 45000.5))
		must(f, x.SetCellStyle("Sheet1", "A2", "A2", id))
		must(f, x.SetCellFormula("Sheet1", "B1", "A1&$A$2", excelize.FormulaOpts{Type: &shared, Ref: &ref}))
		must(f, x.MergeCell("Sheet1", "C1", "D2"))
	})
}

// FuzzRead sends arbitrary bytes and queries.
func FuzzRead(f *testing.F) {
	f.Add(fuzzSeed(f), uint8(1), uint8(1), uint16(200), uint32(4096))
	f.Add([]byte("PK\x03\x04 garbage"), uint8(1), uint8(1), uint16(1), uint32(4096))
	f.Add(append(slices.Clone(oleMagic), make([]byte, 1024)...), uint8(2), uint8(9), uint16(500), uint32(1<<20))

	for _, value := range notFinite {
		f.Add(fractionBook(f, value), uint8(1), uint8(1), uint16(200), uint32(4096))
	}

	f.Fuzz(func(t *testing.T, data []byte, sheet, from uint8, count uint16, maxBytes uint32) {
		if len(data) > fuzzMaxBytes {
			t.Skip()
		}
		checkRead(t, data, Query{
			Sheet: int(sheet) + 1, From: int(from) + 1,
			Count: int(count%500) + 1, MaxBytes: int(maxBytes%(1<<20-4096)) + 4096,
		})
	})
}

// FuzzReadParts puts arbitrary XML where a workbook keeps its parts, so that the
// mutations reach past the archive.
func FuzzReadParts(f *testing.F) {
	seed := fuzzSeed(f)
	zr, err := zip.NewReader(bytes.NewReader(seed), int64(len(seed)))
	must(f, err)
	part := func(name string) []byte {
		r, err := zr.Open(name)
		must(f, err)
		b, err := io.ReadAll(r)
		must(f, err)

		return b
	}
	f.Add(part(sheetPart), part("xl/sharedStrings.xml"), part("xl/styles.xml"), part(workbookPart))
	f.Add([]byte(sheetXML(`<sheetData><row><c t="s" s="1"><v>0</v></c></row></sheetData>`)), []byte("<sst><si/></sst>"), []byte("<styleSheet><cellXfs/></styleSheet>"), part(workbookPart))

	for _, value := range notFinite {
		f.Add([]byte(sheetXML(`<sheetData><row><c><v>`+value+`</v></c></row></sheetData>`)), []byte("<sst/>"), []byte(styled("# ?/?")), part(workbookPart))
	}

	f.Fuzz(func(t *testing.T, sheetData, strs, styles, wb []byte) {
		if len(sheetData)+len(strs)+len(styles)+len(wb) > fuzzMaxBytes {
			t.Skip()
		}
		data := rezip(t, seed, map[string]string{
			sheetPart: string(sheetData), "xl/sharedStrings.xml": string(strs),
			"xl/styles.xml": string(styles), workbookPart: string(wb),
		})
		checkRead(t, data, Query{Sheet: 1, From: 1, Count: 500, MaxBytes: 4096})
	})
}
