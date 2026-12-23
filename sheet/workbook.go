package sheet

import (
	"encoding/xml"
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	workbookPart = "xl/workbook.xml"
	relsPart     = "xl/_rels/workbook.xml.rels"

	// The bounds of the style part, whose number formats are kept. Excel itself
	// allows 64,000 cell formats.
	maxStyleBytes    = 8 << 20
	maxStyleElements = 100_000
	maxNumFmts       = 2_000
	maxFmtCodeBytes  = 512

	maxSheetNameBytes = 255

	// maxStringBytes is how much of a string is kept: more than a cell shows,
	// with every character written as an escape of seven bytes.
	maxStringBytes = 8 * maxCellRunes
)

// workbook is what the package says about itself.
type workbook struct {
	sheets   []sheetEntry
	date1904 bool
	strings  string // part of the shared strings, "" when there is none
	styles   string // part of the styles, "" when there is none
}

// sheetEntry is one sheet of the workbook. part is "" for a sheet that holds no
// cells (a chart).
type sheetEntry struct {
	name   string
	hidden bool
	part   string
	rid    string
}

type relation struct{ kind, part string }

type relsVisitor struct{ rels map[string]relation }

func (v *relsVisitor) start(el xml.StartElement) error {
	if el.Name.Local != "Relationship" || attr(el, "TargetMode") == "External" {
		return nil
	}
	if len(v.rels) >= maxParts {
		return ErrTooLarge
	}

	target := attr(el, "Target")
	if strings.HasPrefix(target, "/") {
		target = strings.TrimPrefix(path.Clean(target), "/")
	} else {
		target = path.Join("xl", target)
	}
	kind := attr(el, "Type")
	v.rels[attr(el, "Id")] = relation{kind: kind[strings.LastIndexByte(kind, '/')+1:], part: strings.ToLower(target)}

	return nil
}

func (v *relsVisitor) end(string) error { return nil }
func (v *relsVisitor) text([]byte)      {}

type workbookVisitor struct{ wb *workbook }

func (v *workbookVisitor) start(el xml.StartElement) error {
	switch el.Name.Local {
	case "workbookPr":
		d := attr(el, "date1904")
		v.wb.date1904 = d == "1" || d == "true"
	case "sheet":
		if len(v.wb.sheets) >= maxSheets {
			return ErrTooLarge
		}
		s := sheetEntry{name: attr(el, "name")}
		if len(s.name) > maxSheetNameBytes || !utf8.ValidString(s.name) {
			return ErrCorrupt
		}
		state := attr(el, "state")
		s.hidden = state == "hidden" || state == "veryHidden"
		// The relation id is the attribute named id in a namespace; the plain
		// sheetId beside it has another local name.
		s.rid = attr(el, "id")
		v.wb.sheets = append(v.wb.sheets, s)
	}

	return nil
}

func (v *workbookVisitor) end(string) error { return nil }
func (v *workbookVisitor) text([]byte)      {}

func (a *archive) workbook() (*workbook, error) {
	rels := &relsVisitor{rels: map[string]relation{}}
	if err := a.walk(relsPart, rels); err != nil {
		return nil, err
	}
	wb := &workbook{}
	if err := a.walk(workbookPart, &workbookVisitor{wb: wb}); err != nil {
		return nil, err
	}
	if len(wb.sheets) == 0 {
		return nil, ErrCorrupt
	}

	used := map[string]bool{}
	for i := range wb.sheets {
		rel, ok := rels.rels[wb.sheets[i].rid]
		if !ok {
			return nil, ErrCorrupt
		}
		if rel.kind != "worksheet" {
			continue
		}
		// Two sheets over one part would read it once per sheet.
		if a.parts[rel.part] == nil || used[rel.part] {
			return nil, ErrCorrupt
		}
		used[rel.part] = true
		wb.sheets[i].part = rel.part
	}

	for _, rel := range rels.rels {
		if a.parts[rel.part] == nil {
			continue
		}
		switch rel.kind {
		case "sharedStrings":
			wb.strings = rel.part
		case "styles":
			wb.styles = rel.part
		}
	}

	return wb, nil
}

// cutText accumulates the text of an element, keeping no more than max bytes.
type cutText struct {
	b   []byte
	max int
}

func (t *cutText) reset() { t.b = t.b[:0] }

func (t *cutText) add(data []byte) {
	if room := t.max - len(t.b); room > 0 {
		t.b = append(t.b, data[:min(room, len(data))]...)
	}
}

func (t *cutText) String() string { return strings.ToValidUTF8(string(t.b), "") }

// cutRunes cuts s to at most n characters and reports whether it did.
func cutRunes(s string, n int) (string, bool) {
	if len(s) <= n {
		return s, false
	}
	count := 0
	for i := range s {
		if count == n {
			return s[:i], true
		}
		count++
	}

	return s, false
}

// escaped is how the format writes a character XML cannot hold, such as a
// carriage return.
var escaped = regexp.MustCompile(`_x[0-9A-Fa-f]{4}_`)

func unescape(s string) string {
	if !strings.Contains(s, "_x") {
		return s
	}

	return escaped.ReplaceAllStringFunc(s, func(m string) string {
		n, err := strconv.ParseUint(m[2:6], 16, 32)
		if err != nil {
			return m
		}

		return string(rune(n))
	})
}

// stringItem collects the text of one string: a shared string item or an inline
// one, plain or in rich text runs. A phonetic guide is not part of it.
type stringItem struct {
	buf      cutText
	inT      bool
	phonetic int
}

// newStringItem keeps enough bytes to tell that a string is longer than a cell
// may show.
func newStringItem() stringItem { return stringItem{buf: cutText{max: maxStringBytes}} }

func (s *stringItem) value() string { return unescape(s.buf.String()) }

func (s *stringItem) start(name string) {
	switch name {
	case "rPh":
		s.phonetic++
	case "t":
		s.inT = s.phonetic == 0
	}
}

func (s *stringItem) end(name string) {
	switch name {
	case "rPh":
		s.phonetic--
	case "t":
		s.inT = false
	}
}

func (s *stringItem) text(data []byte) {
	if s.inT {
		s.buf.add(data)
	}
}

// sharedStrings walks the shared strings, handing each to fn with its index.
type sharedStrings struct {
	item  stringItem
	in    bool
	index int
	fn    func(index int, s string)
}

func (v *sharedStrings) start(el xml.StartElement) error {
	if el.Name.Local == "si" {
		v.in = true
		v.item.buf.reset()

		return nil
	}
	if v.in {
		v.item.start(el.Name.Local)
	}

	return nil
}

func (v *sharedStrings) end(name string) error {
	if name == "si" && v.in {
		v.in = false
		v.fn(v.index, v.item.value())
		v.index++

		return nil
	}
	v.item.end(name)

	return nil
}

func (v *sharedStrings) text(data []byte) { v.item.text(data) }

func (a *archive) sharedStrings(part string, fn func(index int, s string)) error {
	if part == "" {
		return nil
	}

	return a.walk(part, &sharedStrings{item: newStringItem(), fn: fn})
}

// styleTable is what the cells' number formats are read from.
type styleTable struct {
	xfs   []int          // number format of each cell style, by the cell's style index
	codes map[int]string // the file's own number formats
}

type styleVisitor struct {
	t                  styleTable
	elements           int
	inCellXfs, inCodes bool
}

func (v *styleVisitor) start(el xml.StartElement) error {
	if v.elements++; v.elements > maxStyleElements {
		return ErrTooLarge
	}
	switch el.Name.Local {
	case "cellXfs":
		v.inCellXfs = true
	case "numFmts":
		v.inCodes = true
	case "xf":
		if v.inCellXfs {
			id, _ := strconv.Atoi(attr(el, "numFmtId"))
			v.t.xfs = append(v.t.xfs, id)
		}
	case "numFmt":
		// The formats of conditional styles stand elsewhere and are not the cells'.
		if !v.inCodes {
			break
		}
		code := attr(el, "formatCode")
		if len(code) > maxFmtCodeBytes {
			return ErrCorrupt
		}
		if len(v.t.codes) >= maxNumFmts {
			return ErrTooLarge
		}
		if id, err := strconv.Atoi(attr(el, "numFmtId")); err == nil {
			v.t.codes[id] = code
		}
	}

	return nil
}

func (v *styleVisitor) end(name string) error {
	switch name {
	case "cellXfs":
		v.inCellXfs = false
	case "numFmts":
		v.inCodes = false
	}

	return nil
}

func (v *styleVisitor) text([]byte) {}

// styles reads the style part's number formats; nil when there is none.
func (a *archive) styles(part string) (*styleTable, error) {
	if part == "" {
		return nil, nil
	}
	if a.parts[part].UncompressedSize64 > maxStyleBytes {
		return nil, ErrTooLarge
	}
	v := &styleVisitor{t: styleTable{codes: map[int]string{}}}
	if err := a.walk(part, v); err != nil {
		return nil, err
	}

	return &v.t, nil
}
