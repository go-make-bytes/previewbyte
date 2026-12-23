package sheet

import (
	"encoding/xml"
	"strconv"

	"github.com/xuri/excelize/v2"
)

const (
	// maxFormulaBytes is how much of a formula is kept: Excel's own limit is 8,192
	// characters.
	maxFormulaBytes = 8 << 10
	// The bounds of the shared formulas a sheet may define.
	maxShared      = 100_000
	maxSharedBytes = 8 << 20
	// maxMerges is the most merged ranges that may touch the rows asked for.
	maxMerges = 20_000
	// minCellBytes is less than the shortest encoded cell with something in it.
	minCellBytes = 20
)

// cell is one cell with something in it, as stored.
type cell struct {
	col     int
	style   int
	kind    string // the stored type: "", "n", "s", "str", "inlineStr", "b", "e", "d"
	value   string // the stored value; for "inlineStr" the string
	sst     int    // index of the shared string, for "s"
	formula string
	si      int  // shared formula index, -1 when the cell takes no shared formula
	stored  bool // the file holds a value, be it an empty one
}

type row struct {
	number  int
	cells   []cell
	partial bool // collecting stopped inside this row
	hidden  bool
}

type master struct {
	row, col int
	formula  string
}

type mergeRange struct{ col1, row1, col2, row2 int }

// window is the rows collected from the sheet asked for.
type window struct {
	from, count, maxBytes int

	rows   []row
	bytes  int // less than what the collected cells will take encoded
	full   bool
	next   int // first row with something in it that was not collected, 0 for none
	shared map[int]master
	held   int // bytes of the shared formulas
	merges []mergeRange
}

// covered reports whether the cell is hidden under a merged range: only the first
// cell of one has a value.
func (w *window) covered(r, c int) bool {
	for _, m := range w.merges {
		if r >= m.row1 && r <= m.row2 && c >= m.col1 && c <= m.col2 && (r != m.row1 || c != m.col1) {
			return true
		}
	}

	return false
}

// add takes a cell of row r into the window, when it belongs there.
func (w *window) add(r int, hidden bool, c cell, size int) {
	if r < w.from || w.next != 0 {
		return
	}
	last := len(w.rows) - 1
	started := last >= 0 && w.rows[last].number == r
	switch {
	case !started && (len(w.rows) == w.count || w.full):
		w.next = r
	case w.full:
		w.rows[last].partial = true
	default:
		if !started {
			w.rows = append(w.rows, row{number: r, hidden: hidden})
			last++
		}
		w.rows[last].cells = append(w.rows[last].cells, c)
		w.bytes += minCellBytes + size
		w.full = w.bytes > w.maxBytes
	}
}

// sheetScan streams one sheet: it measures what the sheet holds and, for the sheet
// asked for, fills the window. Rows and cells must be in ascending order, as the
// format requires.
type sheetScan struct {
	a       *archive
	lengths []uint16 // bytes of each shared string as shown, 0 for an empty one
	win     *window  // nil for a sheet that is only measured

	rows, columns int

	rowHidden bool
	// The columns hidden, the last one a range of them ended at, and those that
	// hold something: kept for the sheet asked for.
	hidden, used []bool
	lastCol      int

	inData   bool // inside sheetData, the only place rows and cells are
	row, col int
	inCell   bool
	cur      cell
	part     byte // the element of the cell whose text is being read: 'v', 'f' or 0
	v, f     cutText
	inline   stringItem
	inIS     bool
	sharedF  bool
	sharedAt bool // the cell defines the shared formula it names
	cells    int
}

func (s *sheetScan) start(el xml.StartElement) error {
	name := el.Name.Local
	switch {
	case s.inIS:
		s.inline.start(name)
	case name == "sheetData":
		s.inData = true
	case name == "col" && !s.inData && s.win != nil:
		return s.column(el)
	case name == "row" && s.inData:
		r := s.row + 1
		if v := attr(el, "r"); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil {
				return ErrCorrupt
			}
			r = n
		}
		if r <= s.row || r > excelize.TotalRows {
			return ErrCorrupt
		}
		s.row, s.col = r, 0
		s.rowHidden = isTrue(attr(el, "hidden")) || isTiny(attr(el, "ht"))
	case name == "c" && s.inData:
		return s.startCell(el)
	case s.inCell && name == "v":
		s.part = 'v'
		s.cur.stored = true
	case s.inCell && name == "f":
		s.part = 'f'
		s.sharedF = attr(el, "t") == "shared"
		if s.sharedF {
			si, err := strconv.Atoi(attr(el, "si"))
			if err != nil || si < 0 {
				return ErrCorrupt
			}
			s.cur.si = si
			s.sharedAt = attr(el, "ref") != ""
		}
	case s.inCell && name == "is":
		s.inIS = true
		s.cur.stored = true
	case name == "mergeCell" && s.win != nil:
		return s.merge(attr(el, "ref"))
	}

	return nil
}

func (s *sheetScan) startCell(el xml.StartElement) error {
	col := s.col + 1
	if ref := attr(el, "r"); ref != "" {
		c, r, err := excelize.CellNameToCoordinates(ref)
		if err != nil || r != s.row {
			return ErrCorrupt
		}
		col = c
	}
	if s.row == 0 || col <= s.col || col > excelize.MaxColumns {
		return ErrCorrupt
	}
	s.col = col

	s.cur = cell{col: col, kind: attr(el, "t"), si: -1}
	if v := attr(el, "s"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return ErrCorrupt
		}
		s.cur.style = n
	}
	s.inCell, s.sharedF, s.sharedAt, s.part = true, false, false, 0
	s.v.reset()
	s.f.reset()
	s.inline.buf.reset()

	return nil
}

func (s *sheetScan) end(name string) error {
	switch {
	case s.inIS && name != "is":
		s.inline.end(name)
	case name == "is":
		s.inIS = false
	case name == "sheetData":
		s.inData = false
	case name == "v" || name == "f":
		s.part = 0
	case name == "c" && s.inCell:
		s.inCell = false

		return s.endCell()
	}

	return nil
}

func (s *sheetScan) text(data []byte) {
	switch {
	case s.inIS:
		s.inline.text(data)
	case s.part == 'v':
		s.v.add(data)
	case s.part == 'f':
		s.f.add(data)
	}
}

func (s *sheetScan) endCell() error {
	if s.cells++; s.cells%1024 == 0 && s.a.expired() {
		return ErrTooLarge
	}

	c := s.cur
	c.formula = s.f.String()
	size := len(c.formula)

	switch c.kind {
	case "inlineStr":
		c.value = s.inline.value()
		size += len(c.value)
	case "s":
		c.value = s.v.String()
		if c.value != "" {
			i, err := strconv.Atoi(c.value)
			if err != nil || i < 0 || i >= len(s.lengths) {
				return ErrCorrupt
			}
			c.sst = i
			if s.lengths[i] == 0 {
				c.value = ""
			}
			size += int(s.lengths[i])
		}
	case "str":
		c.value = unescape(s.v.String())
		size += len(c.value)
	default:
		c.value = s.v.String()
		size += len(c.value)
	}

	if s.win != nil && s.sharedF && s.sharedAt && c.formula != "" && s.win.next == 0 && !s.win.full {
		s.win.held += len(c.formula)
		if len(s.win.shared) >= maxShared || s.win.held > maxSharedBytes {
			return ErrTooLarge
		}
		s.win.shared[c.si] = master{row: s.row, col: c.col, formula: c.formula}
	}

	if c.value == "" && c.formula == "" && c.si < 0 {
		return nil
	}
	s.rows = s.row
	s.columns = max(s.columns, c.col)
	if s.win != nil {
		if s.used == nil {
			s.used = make([]bool, excelize.MaxColumns+1)
		}
		s.used[c.col] = true
		s.win.add(s.row, s.rowHidden, c, size)
	}

	return nil
}

func isTrue(v string) bool { return v == "1" || v == "true" }

// isTiny reports a row height or column width too small to show anything.
func isTiny(v string) bool {
	n, err := strconv.ParseFloat(v, 64)

	return err == nil && n < 0.1
}

// column notes a range of hidden columns. The ranges are in ascending order and do
// not overlap, as the format requires.
func (s *sheetScan) column(el xml.StartElement) error {
	from, err1 := strconv.Atoi(attr(el, "min"))
	to, err2 := strconv.Atoi(attr(el, "max"))
	if err1 != nil || err2 != nil || from <= s.lastCol || to < from || to > excelize.MaxColumns {
		return ErrCorrupt
	}
	s.lastCol = to
	if !isTrue(attr(el, "hidden")) && !isTiny(attr(el, "width")) {
		return nil
	}
	if s.hidden == nil {
		s.hidden = make([]bool, excelize.MaxColumns+1)
	}
	for c := from; c <= to; c++ {
		s.hidden[c] = true
	}

	return nil
}

// hiddenNames are the letters of the hidden columns that hold something.
func (s *sheetScan) hiddenNames() ([]string, error) {
	names := []string{}
	if s.hidden == nil || s.used == nil {
		return names, nil
	}
	for c, hidden := range s.hidden {
		if !hidden || !s.used[c] {
			continue
		}
		name, err := excelize.ColumnNumberToName(c)
		if err != nil {
			return nil, ErrCorrupt
		}
		names = append(names, name)
	}

	return names, nil
}

// merge keeps a merged range that touches the collected rows. The ranges come
// after the cells in a sheet.
func (s *sheetScan) merge(ref string) error {
	w := s.win
	if len(w.rows) == 0 {
		return nil
	}
	var m mergeRange
	for i := range len(ref) {
		if ref[i] != ':' {
			continue
		}
		var err1, err2 error
		m.col1, m.row1, err1 = excelize.CellNameToCoordinates(ref[:i])
		m.col2, m.row2, err2 = excelize.CellNameToCoordinates(ref[i+1:])
		if err1 != nil || err2 != nil {
			return ErrCorrupt
		}
		if m.row2 >= w.rows[0].number && m.row1 <= w.rows[len(w.rows)-1].number {
			if len(w.merges) >= maxMerges {
				return ErrTooLarge
			}
			w.merges = append(w.merges, m)
		}
	}

	return nil
}
