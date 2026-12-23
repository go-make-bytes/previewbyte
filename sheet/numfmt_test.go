package sheet

import (
	"fmt"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/go-quicktest/qt"
)

// styled is a style part whose cell style i has the number format codes[i].
func styled(codes ...string) string {
	escape := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
	var fmts, xfs strings.Builder
	for i, code := range codes {
		fmt.Fprintf(&fmts, `<numFmt numFmtId="%d" formatCode="%s"/>`, 164+i, escape.Replace(code))
		fmt.Fprintf(&xfs, `<xf numFmtId="%d"/>`, 164+i)
	}

	return `<styleSheet><numFmts>` + fmts.String() + `</numFmts><cellStyleXfs><xf numFmtId="9"/></cellStyleXfs><cellXfs>` +
		xfs.String() + `</cellXfs><dxfs><dxf><numFmt numFmtId="164" formatCode="0%"/></dxf></dxfs></styleSheet>`
}

// shown is the text of one cell holding value under the format code, which is the
// file's first cell style.
func shown(t testing.TB, code, value string, date1904 bool) Cell {
	t.Helper()
	parts := map[string]string{
		"xl/styles.xml": styled(code),
		sheetPart:       sheetXML(`<sheetData><row r="1"><c r="A1"><v>` + value + `</v></c></row></sheetData>`),
	}
	if date1904 {
		parts[workbookPart] = `<workbook xmlns:r="r"><workbookPr date1904="1"/><sheets><sheet name="S" sheetId="1" r:id="rId1"/></sheets></workbook>`
	}
	a := read(t, rezip(t, rawBook(t, ""), parts), whole)
	qt.Assert(t, qt.HasLen(a.Rows, 1))

	return a.Rows[0].Cells[0]
}

func TestNumberFormats(t *testing.T) {
	for _, c := range []struct{ code, value, want string }{
		// Rounding is decimal, half away from zero.
		{"0.00", "1.005", "1.01"},
		{"0.00", "8.325", "8.33"},
		{"0.00", "-1.005", "-1.01"},
		{"0.00", "2.675", "2.68"},
		{"0.00", "999.995", "1000.00"},
		{"#,##0.00", "999.995", "1,000.00"},
		{"0", "2.5", "3"},
		{"0%", "0.125", "13%"},
		{"0.0%", "0.0005", "0.1%"},
		{"#,##0,", "1234500", "1,235"},
		{`#,##0.0,"k"`, "1250", "1.3k"},
		{`0.0,,"M"`, "1250000", "1.3M"},
		{"0.00E+00", "1.005", "1.01E+00"},
		{"0.00E+00", "-0.000012345", "-1.23E-05"},
		{"0.0E+0", "9.95", "1.0E+1"},
		{"##0.0E+0", "1234567.891", "1.2E+6"},
		{"##0.0E+0", "999960", "1.0E+6"},
		{"# ?/?", "2.5", "2 1/2"},
		{"# ?/?", "0.5", " 1/2"},
		{"# ??/??", "-1.005", "-1      "},
		{"# ?/8", "0.3", " 2/8"},
		{"?/?", "1.5", "3/2"},
		// Spaced thousands, every group of them.
		{"# ### ##0.00", "1234567.891", "1 234 567.89"},
		{`#\ ###\ ##0.00`, "1234567.891", "1 234 567.89"},
		{"# ### ##0.00", "1234.5", "1 234.50"},
		{`#\ ###\ ##0.00`, "1234.5", "1 234.50"},
		{"# ##0.00", "10170.0977", "10 170.10"},
		{"# ##0.00", "1234567.891", "1234 567.89"},
		{"# ##0.00", "-1", "-1.00"},
		// The words around General, and literals in places.
		{`General" kg"`, "12", "12 kg"},
		{`"Nr. "General`, "12", "Nr. 12"},
		{`General\ "m"`, "-0.5", "-0.5 m"},
		{`00\-00`, "1234", "12-34"},
		{"000000", "42", "000042"},
		{"#.##", "5", "5."},
		{"0.0##", "1.5", "1.5"},
		{`0.00;(0.00);"nil"`, "0", "nil"},
		{`0.00;(0.00);"nil"`, "-2", "(2.00)"},
		{`[>=1000]#,##0;0.00`, "1500", "1,500"},
		{`[>=1000]#,##0;0.00`, "-1", "-1.00"},
		{`#,##0.00\ [$€-426]`, "1234.5", "1,234.50 €"},
		{"@", "1.5", "1.5"},
		// Elapsed time.
		{"[h]:mm", "1.5", "36:00"},
		{"[h]:mm:ss", "1.0000115740740741", "24:00:01"},
		{"[mm]:ss", "0.5", "720:00"},
		{"[ss].00", "0.00001", "00.86"},
		{"[h]:mm", "0.999999", "24:00"},
		{"[h]:mm:ss", "-0.004", "-0:05:46"},
		// A time of day.
		{"mm:ss.0", "10170.0977", "20:41.3"},
		{"h:mm", "0.354166666666667", "8:30"},
		{"hh:mm:ss", "45000.5", "12:00:00"},
		{"h:mm AM/PM", "0", "12:00 AM"},
		{"h:mm AM/PM", "0.75", "6:00 PM"},
		{`#\ ##0,00`, "-1", "-001"},
		{"General", "1.23E+15", "1.23E+15"},
		{"yyyy-mm-dd hh:mm:ss.000", "45000.123456789", "2023-03-15 02:57:46.667"},
		{"mm:ss.00", "0.000011574074", "00:01.00"},
		{"General", "123456789012", "123456789012"},
		// Not a number a format can take.
		{"# ?/?", "NaN", "NaN"},
		{"# ?/?", "nan", "nan"},
		{"# ??/??", "Inf", "Inf"},
		{"# ?/?", "+Inf", "+Inf"},
		{"# ?/?", "-inf", "-inf"},
		{"# ?/?", "Infinity", "Infinity"},
		{"# ?/?", "1e999", "1e999"},
		{"0.00", "-1e999", "-1e999"},
		{"dd.mm.yyyy", "NaN", "NaN"},
		{"[h]:mm", "Infinity", "Infinity"},
		{"dd.mm.yyyy", "-1", "-1"},
		{"dd.mm.yyyy", "1e300", "1E+300"},
		{"General", "NaN", "NaN"},
	} {
		qt.Check(t, qt.Equals(shown(t, c.code, c.value, false).Text, c.want), qt.Commentf("%s of %s", c.code, c.value))
	}

	qt.Check(t, qt.Equals(shown(t, "[h]:mm", "1.5", true).Text, "36:00"))
	qt.Check(t, qt.Equals(shown(t, "[mm]:ss", "0.5", true).Text, "720:00"))
	qt.Check(t, qt.Equals(shown(t, "dd.mm.yyyy", "0", true).Text, "01.01.1904"))
	qt.Check(t, qt.Equals(shown(t, "dd.mm.yyyy hh:mm", "45000.5", true).Text, "16.03.2027 12:00"))
}

// Every value up to 999.995 that ends in half a cent is rounded as decimal
// arithmetic rounds it.
func TestHalfCents(t *testing.T) {
	f := &formatter{styles: &styleTable{xfs: []int{2, 4}}}
	wrong, n := 0, 0
	for milli := int64(5); milli <= 999_995; milli += 10 {
		// The stored form of the value, and the cents it rounds to by integers.
		stored := big.NewRat(milli, 1000).FloatString(3)
		cents := (milli + 5) / 10
		want := fmt.Sprintf("%d.%02d", cents/100, cents%100)
		grouped := want
		if cents >= 100_000 {
			grouped = fmt.Sprintf("%d,%03d.%02d", cents/100_000, cents/100%1000, cents%100)
		}
		a, _ := f.format(0, "", stored)
		b, _ := f.format(1, "", stored)
		c, _ := f.format(0, "", "-"+stored)
		if a != want || b != grouped || c != "-"+want {
			wrong++
		}
		n++
	}
	qt.Assert(t, qt.Equals(wrong, 0))
	qt.Assert(t, qt.Equals(n, 100_000))
}

// A date format with sections or conditions is applied by the section the value
// takes; letters of time units beside a number's places are no time.
func TestSectionsAndUnits(t *testing.T) {
	for _, c := range []struct{ code, value, want string }{
		{"[<1]h:mm;dd.mm.yyyy", "45000", "15.03.2023"},
		{"[<1]h:mm;dd.mm.yyyy", "0.5", "12:00"},
		{`[=0]"-";dd.mm.yyyy`, "45000", "15.03.2023"},
		{`[=0]"-";dd.mm.yyyy`, "0", "-"},
		{`[>=1]dd.mm.yyyy;h:mm`, "45000", "15.03.2023"},
		{`dd.mm.yyyy;"none"`, "45000", "15.03.2023"},
		{"0.0 h", "8.5", "8.5 h"},
		{"#,##0.00 Ls", "1234.5", "1,234.50 Ls"},
		{"0 mm", "12", "12 mm"},
		{"0 days", "3", "3 days"},
		{"General h", "8.5", "8.5 h"},
		{"0.00 S", "2", "2.00 S"},
		{"yyyy 0", "45000", "45000"},
		{"0 h:mm", "1.5", "1.5"},
		{"[h] 0", "1.5", "1.5"},
		{"ss.00", "0.00001", "00.86"},
		{"D.M.YYYY", "45000", "15.3.2023"},
		{"H:MM", "0.5", "12:00"},
	} {
		qt.Check(t, qt.Equals(shown(t, c.code, c.value, false).Text, c.want), qt.Commentf("%s of %s", c.code, c.value))
	}
}

// A value whose format shows nothing of it is given, and marked.
func TestFormatShowsNothing(t *testing.T) {
	data := rezip(t, rawBook(t, `<cols><col min="6" max="6" width="0.0"/><col min="7" max="7" width="0.05"/><col min="8" max="8" width="0.1"/></cols><sheetData>`+
		`<row r="1"><c r="A1" t="inlineStr"><is><t>unseen</t></is></c><c r="B1"><v>12.5</v></c><c r="C1" s="1"><v>-1</v></c><c r="D1" s="1"><v>1</v></c>`+
		`<c r="E1" s="1" t="inlineStr"><is><t>seen</t></is></c><c r="F1" s="2"><v>1</v></c><c r="G1" s="2"><v>2</v></c><c r="H1" s="2"><v>3</v></c></row>`+
		`<row r="2" ht="0.05"><c r="A2" s="2"><v>1</v></c></row><row r="3" ht="0.1"><c r="A3" s="2"><v>1</v></c></row>`+
		`</sheetData>`), map[string]string{"xl/styles.xml": styled(";;;", "0;;0", "0")})
	got := cells(read(t, data, whole))
	qt.Assert(t, qt.Equals(got["A1"], Cell{Ref: "A1", Text: "unseen", Hidden: true}))
	qt.Assert(t, qt.Equals(got["B1"], Cell{Ref: "B1", Text: "12.5", Hidden: true}))
	qt.Assert(t, qt.Equals(got["C1"], Cell{Ref: "C1", Text: "-1", Hidden: true}))
	qt.Assert(t, qt.Equals(got["D1"], Cell{Ref: "D1", Text: "1"}))
	qt.Assert(t, qt.Equals(got["E1"], Cell{Ref: "E1", Text: "seen"}))

	a := read(t, data, whole)
	qt.Assert(t, qt.DeepEquals(a.HiddenColumns, []string{"F", "G"}))
	qt.Assert(t, qt.IsTrue(a.Rows[1].Hidden))
	qt.Assert(t, qt.IsFalse(a.Rows[2].Hidden))
}

// What a person does not see is marked, and a formula with no stored result.
func TestMarks(t *testing.T) {
	data := rawBook(t, `<sheetFormatPr defaultRowHeight="15"/><cols><col min="2" max="3" hidden="1"/><col min="4" max="4" width="0" customWidth="1"/>`+
		`<col min="5" max="16384" hidden="true"/></cols><sheetData>`+
		`<row r="1"><c r="A1"><v>1</v></c><c r="B1"><v>2</v></c><c r="D1"><v>4</v></c></row>`+
		`<row r="2" hidden="1"><c r="A2"><v>3</v></c><c r="F2"><f>1</f></c></row>`+
		`<row r="3"><c r="A3"><f>1</f><v></v></c><c r="B3" t="str"><f>""</f><v></v></c><c r="C3" t="str"><f>x</f></c></row>`+
		`<row r="4"><c r="A4"><v>5</v></c><c r="B4"><v>6</v></c></row>`+
		`</sheetData><mergeCells><mergeCell ref="A4:B4"/></mergeCells>`)
	a := read(t, data, whole)

	// C has a cell, E and the thousands after F have none.
	qt.Assert(t, qt.DeepEquals(a.HiddenColumns, []string{"B", "C", "D", "F"}))
	qt.Assert(t, qt.DeepEquals(a.Rows, []Row{
		{Number: 1, Cells: []Cell{{Ref: "A1", Text: "1"}, {Ref: "B1", Text: "2"}, {Ref: "D1", Text: "4"}}},
		{Number: 2, Hidden: true, Cells: []Cell{{Ref: "A2", Text: "3"}, {Ref: "F2", Formula: "1", NoResult: true}}},
		{Number: 3, Cells: []Cell{
			{Ref: "A3", Formula: "1", NoResult: true},
			{Ref: "B3", Formula: `""`},
			{Ref: "C3", Formula: "x", NoResult: true},
		}},
		{Number: 4, Cells: []Cell{{Ref: "A4", Text: "5"}, {Ref: "B4", Text: "6", Hidden: true}}},
	}))

	// The marks are part of the size.
	for _, q := range []Query{{1, 1, 500, 4096}, {1, 2, 500, 4096}} {
		read(t, data, q)
	}

	_, err := testReader().Read(rawBook(t, `<cols><col min="3" max="3"/><col min="1" max="1"/></cols><sheetData/>`), whole)
	qt.Assert(t, qt.ErrorIs(err, ErrCorrupt))
}

// A reading still running long after its time is told once and shows until it
// returns.
func TestStuckReading(t *testing.T) {
	told := make(chan struct{}, 10)
	r := NewReader(Config{
		MaxUnpackedBytes: 1 << 20, Slots: 1, Wait: time.Millisecond, Timeout: time.Millisecond,
		StuckAfter: 10 * time.Millisecond, OnStuck: func() { told <- struct{}{} },
	})
	hold := make(chan struct{})
	r.testHook = func() { <-hold }
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = r.Read(nil, whole)
	}()

	select {
	case <-told:
	case <-time.After(5 * time.Second):
		t.Fatal("not told")
	}
	qt.Assert(t, qt.IsTrue(r.Stuck()))
	close(hold)
	<-done
	qt.Assert(t, qt.IsFalse(r.Stuck()))
	qt.Assert(t, qt.HasLen(told, 0))

	// A reading that ends in time is never counted.
	r.testHook = nil
	_, _ = r.Read(nil, whole)
	time.Sleep(30 * time.Millisecond)
	qt.Assert(t, qt.IsFalse(r.Stuck()))
	qt.Assert(t, qt.Equals(NewReader(Config{Timeout: time.Second}).cfg.StuckAfter, 31*time.Second))
}

// FuzzFormat applies any format code to any stored value: no panic, and it comes
// back.
func FuzzFormat(f *testing.F) {
	for _, code := range []string{"# ### ##0.00", "[<1]h:mm;dd.mm.yyyy", "0.0 h", "#,##0.00 Ls", ";;;", "# ??/??", "##0.0E+0", "[>=1000]#,##0,;0.00", "[h]:mm:ss.000", "dd.mm.yyyy hh:mm:ss.0", "[$-426]mmmm", `General" kg"`, "\"", "[", `\`} {
		f.Add(code, "-1234567.891")
	}
	for _, value := range notFinite {
		f.Add("# ?/?", value)
	}

	f.Fuzz(func(t *testing.T, code, value string) {
		if len(code) > maxFmtCodeBytes {
			t.Skip()
		}
		fm := &formatter{styles: &styleTable{xfs: []int{164}, codes: map[int]string{164: code}}}
		defer fm.close()
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = fm.format(0, "", value)
			_ = fm.hidesText(0)
		}()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("the format did not come back")
		}
	})
}
