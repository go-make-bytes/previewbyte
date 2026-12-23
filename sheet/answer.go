package sheet

import (
	"bytes"
	"encoding/json"
	"math"
	"strconv"
	"strings"

	"github.com/xuri/excelize/v2"
)

// Answer is what a reading gives back.
type Answer struct {
	Readable bool   `json:"readable"` // always true
	Sheets   []Info `json:"sheets"`
	Sheet    int    `json:"sheet"`
	From     int    `json:"from"`
	// HiddenColumns are the letters of the sheet's hidden columns that hold
	// something, in order; empty when there are none.
	HiddenColumns []string `json:"hiddenColumns"`
	Rows          []Row    `json:"rows"`
	Next          *int     `json:"next"` // the row to ask from next, null when the sheet has none
}

// Info is one sheet of the workbook. Rows and Columns are the numbers of the last
// row and the last column that hold something.
type Info struct {
	Number  int    `json:"number"`
	Name    string `json:"name"`
	Hidden  bool   `json:"hidden"`
	Rows    int    `json:"rows"`
	Columns int    `json:"columns"`
}

// Row is one row with something in it.
type Row struct {
	Number int    `json:"number"`
	Cells  []Cell `json:"cells"`
	Cut    bool   `json:"cut,omitempty"`
	Hidden bool   `json:"hidden,omitempty"` // a person does not see the row
}

// Cell is one cell with something in it.
type Cell struct {
	Ref     string `json:"ref"`
	Text    string `json:"text"`              // what a person sees
	Value   string `json:"value,omitempty"`   // the stored value, when it differs
	Formula string `json:"formula,omitempty"` // without the leading "="
	Cut     bool   `json:"cut,omitempty"`
	// Hidden marks a value a person does not see: it lies under a merged range,
	// or the cell's format shows nothing of it.
	Hidden bool `json:"hidden,omitempty"`
	// NoResult marks a formula whose result the file does not hold.
	NoResult bool `json:"noResult,omitempty"`
}

// encode is the one encoding of the answer and of its pieces, so that the size
// counted while filling it is the size sent.
func encode(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, ErrCorrupt
	}

	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func size(v any) (int, error) {
	b, err := encode(v)

	return len(b), err
}

// read answers the query: every sheet is streamed once to measure it, and the one
// asked for fills the window of rows.
func (a *archive) read(q Query) ([]byte, error) {
	wb, err := a.workbook()
	if err != nil {
		return nil, err
	}

	// First the lengths of the shared strings: they say which cells are empty and
	// how much room the others will take.
	var lengths []uint16
	err = a.sharedStrings(wb.strings, func(_ int, s string) {
		s, _ = cutRunes(s, maxCellRunes)
		lengths = append(lengths, uint16(len(s)))
	})
	if err != nil {
		return nil, err
	}

	win := &window{from: q.From, count: q.Count, maxBytes: q.MaxBytes, shared: map[int]master{}}
	answer := Answer{Readable: true, Sheets: make([]Info, 0, len(wb.sheets)), Sheet: q.Sheet, From: q.From, HiddenColumns: []string{}, Rows: []Row{}}
	for i, s := range wb.sheets {
		scan := &sheetScan{a: a, lengths: lengths, v: cutText{max: maxStringBytes}, f: cutText{max: maxFormulaBytes}, inline: newStringItem()}
		if i+1 == q.Sheet {
			scan.win = win
		}
		if s.part != "" {
			if err := a.walk(s.part, scan); err != nil {
				return nil, err
			}
		}
		if scan.win != nil {
			if answer.HiddenColumns, err = scan.hiddenNames(); err != nil {
				return nil, err
			}
		}
		answer.Sheets = append(answer.Sheets, Info{Number: i + 1, Name: s.name, Hidden: s.hidden, Rows: scan.rows, Columns: scan.columns})
	}

	// Then the shared strings the window shows.
	wanted := map[int]string{}
	for _, r := range win.rows {
		for _, c := range r.cells {
			if c.kind == "s" && c.value != "" {
				wanted[c.sst] = ""
			}
		}
	}
	if len(wanted) > 0 {
		err = a.sharedStrings(wb.strings, func(i int, s string) {
			if _, ok := wanted[i]; ok {
				s, cut := cutRunes(s, maxCellRunes)
				if cut {
					// One character more than a cell shows, so that it is marked.
					s += "\u2026"
				}
				wanted[i] = s
			}
		})
		if err != nil {
			return nil, err
		}
	}

	styles, err := a.styles(wb.styles)
	if err != nil {
		return nil, err
	}
	f := &formatter{styles: styles, date1904: wb.date1904}
	defer f.close()

	if err := a.fill(&answer, win, wanted, f, q.MaxBytes); err != nil {
		return nil, err
	}

	return encode(answer)
}

// fill adds rows to the answer while they fit in maxBytes.
func (a *archive) fill(answer *Answer, win *window, strs map[int]string, f *formatter, maxBytes int) error {
	// The longest "next" there can be is counted from the start.
	longest := excelize.TotalRows
	answer.Next = &longest
	total, err := size(answer)
	if err != nil {
		return err
	}
	if total > maxBytes {
		// The list of sheets alone does not fit.
		return ErrTooLarge
	}

	next := win.next
	for i, r := range win.rows {
		first := len(answer.Rows) == 0
		out := Row{Number: r.number, Cells: []Cell{}, Cut: true, Hidden: r.hidden} // "cut" is counted until it is known
		used, err := size(out)
		if err != nil {
			return err
		}
		if !first {
			used++ // the comma between rows
		}

		fits := true
		for n, c := range r.cells {
			if n%256 == 0 && a.expired() {
				return ErrTooLarge
			}
			cl, ok, err := a.cell(win, r.number, c, strs, f)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			cl.Hidden = cl.Hidden || win.covered(r.number, c.col)
			length, err := size(cl)
			if err != nil {
				return err
			}
			if len(out.Cells) > 0 {
				length++
			}
			if total+used+length > maxBytes {
				fits = false
				// The first row's first cell is shortened rather than left out.
				if first && len(out.Cells) == 0 {
					if err := shrink(&cl, maxBytes-total-used); err != nil {
						return err
					}
					out.Cells = append(out.Cells, cl)
				}

				break
			}
			used += length
			out.Cells = append(out.Cells, cl)
		}

		if !first && (!fits || r.partial) {
			next = r.number

			break
		}
		if len(out.Cells) == 0 {
			continue
		}
		out.Cut = !fits || r.partial
		answer.Rows = append(answer.Rows, out)
		n, err := size(out)
		if err != nil {
			return err
		}
		total += n
		if !first {
			total++
		}
		if out.Cut {
			// A row that does not fit is the only one of its answer.
			if i+1 < len(win.rows) {
				next = win.rows[i+1].number
			}

			break
		}
	}

	answer.Next = nil
	if next != 0 {
		answer.Next = &next
	}

	return nil
}

// shrink cuts a cell's strings until it encodes into room bytes.
func shrink(c *Cell, room int) error {
	for n := maxCellRunes / 2; ; n /= 2 {
		c.Text, _ = cutRunes(c.Text, n)
		c.Value, _ = cutRunes(c.Value, n)
		c.Formula, _ = cutRunes(c.Formula, n)
		c.Cut = true
		length, err := size(c)
		if err != nil {
			return err
		}
		if length <= room {
			return nil
		}
		if n == 0 {
			return ErrTooLarge
		}
	}
}

// cell turns a stored cell into the answer's; ok is false when nothing of it is to
// be shown.
func (a *archive) cell(win *window, r int, c cell, strs map[int]string, f *formatter) (Cell, bool, error) {
	ref, err := excelize.CoordinatesToCellName(c.col, r)
	if err != nil {
		return Cell{}, false, ErrCorrupt
	}

	stored, text := c.value, c.value
	unseen := false
	switch c.kind {
	case "s":
		if stored != "" {
			stored = strs[c.sst]
			text = stored
		}
	case "b":
		if stored != "" {
			text = "FALSE"
			if stored == "1" || stored == "true" {
				text = "TRUE"
			}
		}
	case "", "n", "d":
		if stored != "" {
			text, unseen = f.format(c.style, c.kind, stored)
		}
	}
	switch c.kind {
	case "s", "str", "inlineStr":
		unseen = stored != "" && f.hidesText(c.style)
	}

	formula := c.formula
	if formula == "" && c.si >= 0 {
		if m, ok := win.shared[c.si]; ok {
			formula = shiftFormula(m.formula, r-m.row, c.col-m.col)
		}
	}
	if stored == "" && formula == "" {
		return Cell{}, false, nil
	}

	// A formula's empty text is a result; a number that is not there is none.
	out := Cell{Ref: ref, Hidden: unseen, NoResult: formula != "" && (!c.stored || (stored == "" && c.kind != "str"))}
	var cutT, cutV, cutF bool
	out.Text, cutT = cutRunes(text, maxCellRunes)
	if stored != text {
		out.Value, cutV = cutRunes(stored, maxCellRunes)
	}
	out.Formula, cutF = cutRunes(formula, maxCellRunes)
	out.Cut = cutT || cutV || cutF

	return out, true, nil
}

// builtInFormats are the number formats a file names by number alone. Formats 14
// and 22 are "the short date of the reader's machine"; there is none here, so it
// is written the unambiguous way.
var builtInFormats = map[int]string{
	1: "0", 2: "0.00", 3: "#,##0", 4: "#,##0.00", 9: "0%", 10: "0.00%", 11: "0.00E+00", 12: "# ?/?", 13: "# ??/??",
	14: "yyyy-mm-dd", 15: "d-mmm-yy", 16: "d-mmm", 17: "mmm-yy", 18: "h:mm AM/PM", 19: "h:mm:ss AM/PM",
	20: "h:mm", 21: "h:mm:ss", 22: "yyyy-mm-dd hh:mm",
	37: "#,##0 ;(#,##0)", 38: "#,##0 ;[Red](#,##0)", 39: "#,##0.00;(#,##0.00)", 40: "#,##0.00;[Red](#,##0.00)",
	41: `_(* #,##0_);_(* \(#,##0\);_(* "-"_);_(@_)`, 43: `_(* #,##0.00_);_(* \(#,##0.00\);_(* "-"??_);_(@_)`,
	45: "mm:ss", 46: "[h]:mm:ss", 47: "mm:ss.0", 48: "##0.0E+0", 49: "@",
}

// pastDates is one more than the last day a date format shows (31 December 9999).
const pastDates = 2_958_466

// epoch1904 is the day number of 1 January 1904 in the 1900 date system.
const epoch1904 = 1462

// formatter applies the workbook's number formats. Numbers and times are written
// here; dates, with or without a time, by the library, on a scratch workbook of
// one cell.
type formatter struct {
	styles   *styleTable
	date1904 bool
	parsed   map[string][]section
	scratch  *excelize.File
	dates    map[string]int // format code -> style of the scratch workbook
}

const scratchSheet = "Sheet1"

// code is the number format of a cell style, "" for none.
func (f *formatter) code(style int) string {
	if f.styles == nil || style >= len(f.styles.xfs) {
		return ""
	}
	id := f.styles.xfs[style]
	if code, ok := f.styles.codes[id]; ok {
		return code
	}

	return builtInFormats[id]
}

// sections are the parsed sections of a cell style's format, none for no format.
func (f *formatter) sections(style int) []section {
	code := f.code(style)
	if code == "" {
		return nil
	}
	if f.parsed == nil {
		f.parsed = map[string][]section{}
	}
	sections, ok := f.parsed[code]
	if !ok {
		sections = parseFormat(code)
		f.parsed[code] = sections
	}

	return sections
}

// hidesText reports that the style shows nothing of a text: it has a section for
// texts and that one is empty.
func (f *formatter) hidesText(style int) bool {
	sections := f.sections(style)

	return len(sections) >= 4 && sections[3].blank()
}

// format returns the stored value as the cell shows it. A value that is not a
// finite number, or too long to be one a spreadsheet wrote, is shown as it stands
// and goes nowhere further. unseen reports that the cell shows nothing of the
// number; the text is then the plain number.
func (f *formatter) format(style int, kind, value string) (text string, unseen bool) {
	if kind == "d" || len(value) > maxCellRunes {
		return value, false
	}
	x, err := strconv.ParseFloat(value, 64)
	if err != nil || math.IsInf(x, 0) || math.IsNaN(x) {
		return value, false
	}
	sections := f.sections(style)
	if sections == nil {
		return generalNumber(x), false
	}
	s, minus := chooseSection(sections, x)
	if s != nil && s.blank() {
		return generalNumber(x), true
	}

	return f.apply(s, minus, x), false
}

// apply writes the number by the section chosen for it.
func (f *formatter) apply(s *section, minus bool, x float64) string {
	switch {
	case s == nil:
		return generalNumber(x)
	case s.clock():
		// A time of day before the first day is nothing a cell shows.
		if x < 0 && !s.has(tokElapsed) {
			return generalNumber(x)
		}

		return formatClock(s, x, minus)
	case s.has(tokDate):
		if x < 0 || x >= pastDates-epoch1904 {
			return generalNumber(x)
		}

		return f.date(s.dateCode(), x, s.secondPlaces())
	}

	return formatNumber(s, x, minus)
}

// date writes a day number by a date format; when the library cannot, as a plain
// number. places is how many decimals of a second the format shows: the library
// rounds to the second and writes zeros there, so they are put in afterwards.
func (f *formatter) date(code string, x float64, places int) string {
	fraction := ""
	if places > 0 {
		unit := math.Pow(10, float64(places))
		total := math.Floor(x*86_400*unit + 0.5)
		fraction = strconv.FormatFloat(unit+math.Mod(total, unit), 'f', 0, 64)[1:]
		x = math.Floor(total/unit) / 86_400
	}
	// The scratch workbook counts from 1900: a day of the 1904 system is that
	// many days later there. The library does not do this for every value.
	day := x
	if f.date1904 {
		day += epoch1904
	}
	value := strconv.FormatFloat(day, 'f', -1, 64)
	if f.scratch == nil {
		f.scratch = excelize.NewFile()
		f.dates = map[string]int{}
	}
	id, ok := f.dates[code]
	if !ok {
		var err error
		if id, err = f.scratch.NewStyle(&excelize.Style{CustomNumFmt: &code}); err != nil {
			return generalNumber(x)
		}
		f.dates[code] = id
	}
	if err := f.scratch.SetCellDefault(scratchSheet, "A1", value); err != nil {
		return generalNumber(x)
	}
	if err := f.scratch.SetCellStyle(scratchSheet, "A1", "A1", id); err != nil {
		return generalNumber(x)
	}
	text, err := f.scratch.GetCellValue(scratchSheet, "A1")
	if err != nil {
		return generalNumber(x)
	}
	if places > 0 {
		if at := strings.LastIndex(text, "."+strings.Repeat("0", places)); at >= 0 {
			text = text[:at+1] + fraction + text[at+1+places:]
		}
	}

	return text
}

func (f *formatter) close() {
	if f.scratch != nil {
		_ = f.scratch.Close()
	}
}
