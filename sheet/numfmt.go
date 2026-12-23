package sheet

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// This file writes a number as its cell's format shows it. The arithmetic is
// decimal, on the 15 significant digits a spreadsheet keeps, rounding half away
// from zero, and every loop is bounded by the format's length or by a constant.
// Dates are left to the library (formatter.date).

// The kinds of a format's tokens.
const (
	tokLiteral  = 'L'
	tokDigit    = 'D' // 0, # or ?
	tokNumber   = 'n' // 1 to 9, a literal that may be a fixed denominator
	tokPoint    = '.'
	tokComma    = ','
	tokPercent  = '%'
	tokSlash    = '/'
	tokExponent = 'E' // "E+" or "E-"
	tokGeneral  = 'G'
	tokText     = '@'
	tokDate     = 'T' // year, month, day, hour, minute, second or half of the day
	tokElapsed  = 'e' // hours, minutes or seconds in brackets
)

type token struct {
	kind byte
	text string
}

type section struct {
	code   string // the section as written
	tokens []token
	op     string // the condition's operator, "" for none
	bound  float64
}

func (s *section) has(kind byte) bool {
	for _, t := range s.tokens {
		if t.kind == kind {
			return true
		}
	}

	return false
}

func (s *section) matches(x float64) bool {
	switch s.op {
	case "<":
		return x < s.bound
	case "<=":
		return x <= s.bound
	case ">":
		return x > s.bound
	case ">=":
		return x >= s.bound
	case "=":
		return x == s.bound
	case "<>":
		return x != s.bound
	}

	return false
}

// parseFormat splits a format code into its sections and tokens.
func parseFormat(code string) []section {
	sections := []section{{}}
	add := func(kind byte, text string) {
		s := &sections[len(sections)-1]
		s.tokens = append(s.tokens, token{kind: kind, text: text})
	}

	began := 0
	for i := 0; i < len(code); {
		r, n := utf8.DecodeRuneInString(code[i:])
		rest := code[i+n:]
		switch {
		case r == '"':
			end := strings.IndexByte(rest, '"')
			if end < 0 {
				end = len(rest)
			}
			add(tokLiteral, rest[:end])
			n += end + 1
		case r == '\\' || r == '_' || r == '*':
			next, m := utf8.DecodeRuneInString(rest)
			switch {
			case m == 0:
			case r == '\\':
				add(tokLiteral, string(next))
			case r == '_': // the width of the next character
				add(tokLiteral, " ")
			} // "*" repeats the next character to fill the column: nothing here
			n += m
		case r == '[':
			end := strings.IndexByte(rest, ']')
			if end < 0 {
				end = len(rest)
			}
			bracket(&sections[len(sections)-1], rest[:end])
			n += end + 1
		case r == ';':
			sections[len(sections)-1].code = code[began:i]
			began = i + 1
			sections = append(sections, section{})
		case r == '0' || r == '#' || r == '?':
			add(tokDigit, string(r))
		case r >= '1' && r <= '9':
			add(tokNumber, string(r))
		case r == '.' || r == ',' || r == '%' || r == '/' || r == '@':
			add(byte(r), string(r))
		case (r == 'E' || r == 'e') && (strings.HasPrefix(rest, "+") || strings.HasPrefix(rest, "-")):
			add(tokExponent, "E"+rest[:1])
			n++
		case len(code[i:]) >= 7 && strings.EqualFold(code[i:i+7], "General"):
			add(tokGeneral, "")
			n = 7
		case len(code[i:]) >= 5 && strings.EqualFold(code[i:i+5], "AM/PM"):
			add(tokDate, code[i:i+5])
			n = 5
		case len(code[i:]) >= 3 && strings.EqualFold(code[i:i+3], "A/P"):
			add(tokDate, code[i:i+3])
			n = 3
		case strings.ContainsRune("ymdhsYMDHS", r):
			for i+n < len(code) && unicode.ToLower(rune(code[i+n])) == unicode.ToLower(r) {
				n++
			}
			add(tokDate, code[i:i+n]) // as written: it may be a unit
		default:
			add(tokLiteral, string(r))
		}
		i += n
	}
	sections[len(sections)-1].code = code[min(began, len(code)):]
	for i := range sections {
		sections[i].settle()
	}

	return sections
}

// settle decides what the letters of the time units mean in a section that also
// has places for a number: there they are no time, as in "0.0 h" or
// "#,##0.00 Ls". They are kept as written; where the section looks like a date or
// a time all the same, the number is shown plain.
func (s *section) settle() {
	number, letters, dated, decimals := false, false, false, false
	for i, t := range s.tokens {
		switch t.kind {
		case tokPoint:
			// Zeros after the seconds are their decimals, not a number's places.
			decimals = i > 0 && (s.tokens[i-1].kind == tokElapsed || (s.tokens[i-1].kind == tokDate && lower(s.tokens[i-1].text) == 's'))
		case tokDigit:
			number = number || !decimals || t.text != "0"
		case tokGeneral:
			number, decimals = true, false
		case tokElapsed:
			letters, dated = true, true
		case tokDate:
			letters = true
			first := lower(t.text)
			dated = dated || first == 'a' || ((first == 'y' || first == 'd') && len(t.text) > 1) || (first == 'm' && len(t.text) > 2)
		case tokLiteral:
			dated, decimals = dated || t.text == ":", false
		default:
			decimals = false
		}
	}
	switch {
	case !number || !letters:
	case dated:
		s.tokens = []token{{kind: tokGeneral}}
	default:
		for i := range s.tokens {
			if s.tokens[i].kind == tokDate {
				s.tokens[i].kind = tokLiteral
			}
		}
	}
}

// lower is the first letter of a unit, in lower case.
func lower(s string) byte { return s[0] | 0x20 }

// blank reports that a section writes nothing that can be seen, as in ";;;".
func (s *section) blank() bool {
	for _, t := range s.tokens {
		if t.kind != tokLiteral || strings.TrimSpace(t.text) != "" {
			return false
		}
	}

	return true
}

// dateCode is the section for the library, which takes it alone and knows no
// conditions.
func (s *section) dateCode() string {
	if s.op == "" {
		return s.code
	}

	return condition.ReplaceAllString(s.code, "")
}

var condition = regexp.MustCompile(`\[[<>=][^\]]*\]`)

// bracket reads what stands in brackets: a currency, a condition, an elapsed
// time, or a colour or locale, which change no text.
func bracket(s *section, in string) {
	switch {
	case strings.HasPrefix(in, "$"):
		text, _, _ := strings.Cut(in[1:], "-")
		if text != "" {
			s.tokens = append(s.tokens, token{kind: tokLiteral, text: text})
		}
	case strings.HasPrefix(in, "<") || strings.HasPrefix(in, ">") || strings.HasPrefix(in, "="):
		j := 1
		if len(in) > 1 && (in[1] == '=' || in[1] == '>') {
			j = 2
		}
		if v, err := strconv.ParseFloat(in[j:], 64); err == nil {
			s.op, s.bound = in[:j], v
		}
	default:
		low := strings.ToLower(in)
		if low != "" && (strings.Trim(low, "h") == "" || strings.Trim(low, "m") == "" || strings.Trim(low, "s") == "") {
			s.tokens = append(s.tokens, token{kind: tokElapsed, text: low})
		}
	}
}

// chooseSection picks the section a number is shown by, and whether a minus sign
// is written before it. The section is nil when none applies.
func chooseSection(all []section, x float64) (*section, bool) {
	// The fourth section, or a last one holding "@", is for text.
	numeric := all[:min(len(all), 3)]
	if n := len(numeric); n > 1 && numeric[n-1].has(tokText) {
		numeric = numeric[:n-1]
	}

	conditional := false
	for i := range numeric {
		conditional = conditional || numeric[i].op != ""
	}
	if conditional {
		for i := range numeric {
			if s := &numeric[i]; s.matches(x) {
				// A section for the negative numbers writes its own sign.
				own := (s.op == "<" || s.op == "<=") && s.bound <= 0

				return s, x < 0 && !own
			}
		}
		for i := range numeric {
			if numeric[i].op == "" {
				return &numeric[i], x < 0
			}
		}

		return nil, false
	}

	switch {
	case x < 0 && len(numeric) >= 2:
		return &numeric[1], false
	case x == 0 && len(numeric) >= 3:
		return &numeric[2], false
	}

	return &numeric[0], x < 0
}

// decimal is a number that is not negative: its digits, and how many of them
// stand before the decimal point (it may lie outside them).
type decimal struct {
	digits []byte
	point  int
}

// toDecimal takes the 15 significant digits of a finite number.
func toDecimal(x float64) decimal {
	if x == 0 {
		return decimal{point: 1}
	}
	s := strconv.FormatFloat(math.Abs(x), 'e', 14, 64) // d.dddddddddddddde±x
	mantissa, exp, _ := strings.Cut(s, "e")
	e, _ := strconv.Atoi(exp)

	return decimal{digits: []byte(strings.TrimRight(mantissa[:1]+mantissa[2:], "0")), point: e + 1}
}

// round rounds half up to places decimals and returns the digits before the
// point, without leading zeros, and exactly places digits after it.
func (d decimal) round(places int) (whole, frac string) {
	keep := d.point + places // how many digits stay
	var out []byte
	up := false
	switch {
	case keep < 0:
	case keep >= len(d.digits):
		out = append(append(out, d.digits...), strings.Repeat("0", keep-len(d.digits))...)
	default:
		out = append(out, d.digits[:keep]...)
		up = d.digits[keep] >= '5'
	}
	for i := len(out) - 1; up && i >= 0; i-- {
		if out[i] == '9' {
			out[i] = '0'

			continue
		}
		out[i]++
		up = false
	}
	if up {
		out = append([]byte{'1'}, out...)
	}
	if len(out) < places {
		out = append([]byte(strings.Repeat("0", places-len(out))), out...)
	}
	cut := len(out) - places

	return strings.TrimLeft(string(out[:cut]), "0"), string(out[cut:])
}

// formatNumber writes the finite number x by a section that is not a date or a
// time.
func formatNumber(s *section, x float64, minus bool) string {
	sign := ""
	if minus {
		sign = "-"
	}
	x = math.Abs(x)

	switch {
	case s.has(tokGeneral) || s.has(tokText):
		var out strings.Builder
		for _, t := range s.tokens {
			if t.kind == tokGeneral || t.kind == tokText {
				out.WriteString(generalNumber(x))
			} else {
				out.WriteString(t.text)
			}
		}

		return sign + out.String()
	case fractionSlash(s.tokens) >= 0:
		return sign + formatFraction(s.tokens, fractionSlash(s.tokens), x)
	case s.has(tokExponent) && s.has(tokDigit):
		return sign + formatExponent(s.tokens, x)
	}

	d := toDecimal(x)
	for _, t := range s.tokens {
		if t.kind == tokPercent {
			d.point += 2
		}
	}

	return sign + formatDecimal(s.tokens, d)
}

// formatDecimal writes d by tokens: digit places, a decimal point, thousands
// separated or scaled away by commas, and literals.
func formatDecimal(tokens []token, d decimal) string {
	point, last := len(tokens), -1
	for i, t := range tokens {
		if t.kind == tokPoint && point == len(tokens) {
			point = i
		}
		if t.kind == tokDigit {
			last = i
		}
	}

	// Commas right after the last digit divide by a thousand each; a comma
	// between digits of the whole part separates thousands.
	scaled := map[int]bool{}
	if last >= 0 {
		for i := last + 1; i < len(tokens) && tokens[i].kind == tokComma; i++ {
			scaled[i] = true
			d.point -= 3
		}
		// And right before the point.
		for i := point - 1; i > 0 && point < len(tokens) && tokens[i].kind == tokComma; i-- {
			if !scaled[i] {
				scaled[i] = true
				d.point -= 3
			}
		}
	}
	grouped, places, zeros := false, 0, 0
	var whole []int // the digit places of the whole part
	for i, t := range tokens {
		switch {
		case t.kind == tokDigit && i < point:
			whole = append(whole, i)
			if t.text != "#" {
				zeros++
			}
		case t.kind == tokDigit:
			places++
		case t.kind == tokComma && i < point && !scaled[i] && len(whole) > 0 && i < last:
			grouped = true
		}
	}

	wholeDigits, fracDigits := d.round(places)
	out := make([]string, len(tokens))
	for i, t := range tokens {
		switch t.kind {
		case tokComma:
			// A comma between the places of a grouped whole part is in the number.
			inside := grouped && i < point && i > whole[0] && i < last
			if !scaled[i] && !inside {
				out[i] = ","
			}
		case tokDigit:
		default:
			out[i] = t.text
		}
	}

	switch {
	case grouped:
		padded := wholeDigits
		if len(padded) < zeros {
			padded = strings.Repeat("0", zeros-len(padded)) + padded
		}
		out[whole[0]] = group(padded)
		// A space written between the places is part of the grouping.
		for i := whole[0] + 1; i < whole[len(whole)-1]; i++ {
			if tokens[i].kind == tokLiteral && strings.TrimSpace(out[i]) == "" {
				out[i] = ""
			}
		}
	case len(whole) == 0:
		// A format such as ".00" still shows a whole part that is there.
		if point < len(tokens) {
			out[point] = wholeDigits + out[point]
		}
	default:
		fillWhole(tokens, out, whole, wholeDigits)
	}

	// The decimals: zeros at the end are kept by "0", dropped by "#" and made a
	// space by "?".
	used := len(strings.TrimRight(fracDigits, "0"))
	n := 0
	for i := point; i < len(tokens); i++ {
		if tokens[i].kind != tokDigit {
			continue
		}
		switch {
		case n < used || tokens[i].text == "0":
			out[i] = fracDigits[n : n+1]
		case tokens[i].text == "?":
			out[i] = " "
		}
		n++
	}

	return strings.Join(out, "")
}

// fillWhole puts the digits into the places of the whole part from the right; the
// first place takes all that are left. A space between places with no digit to
// its left separates nothing and is dropped.
func fillWhole(tokens []token, out []string, places []int, digits string) {
	left := len(digits)
	for p := len(places) - 1; p >= 0; p-- {
		i := places[p]
		switch {
		case p == 0 && left > 0:
			out[i], left = digits[:left], 0
		case left > 0:
			out[i], left = digits[left-1:left], left-1
		case tokens[i].text == "0":
			out[i] = "0"
		case tokens[i].text == "?":
			out[i] = " "
		}
	}

	shown := false
	for i := places[0]; i < places[len(places)-1]; i++ {
		if tokens[i].kind == tokDigit {
			shown = shown || out[i] != ""
		} else if !shown && strings.TrimSpace(out[i]) == "" {
			out[i] = ""
		}
	}
}

// group separates thousands with commas.
func group(digits string) string {
	var out strings.Builder
	for i := range len(digits) {
		if i > 0 && (len(digits)-i)%3 == 0 {
			out.WriteByte(',')
		}
		out.WriteByte(digits[i])
	}

	return out.String()
}

// formatExponent writes x in scientific form. The exponent is a multiple of the
// number of places before the point, as in engineering formats.
func formatExponent(tokens []token, x float64) string {
	at := 0
	for at < len(tokens) && tokens[at].kind != tokExponent {
		at++
	}
	step, places, point := 0, 0, false
	for _, t := range tokens[:at] {
		switch {
		case t.kind == tokPoint:
			point = true
		case t.kind == tokDigit && point:
			places++
		case t.kind == tokDigit:
			step++
		}
	}
	step = max(step, 1)

	d := toDecimal(x)
	exp := 0
	if x != 0 {
		e := d.point - 1
		exp = e / step
		if e%step != 0 && e < 0 {
			exp--
		}
		exp *= step
	}
	mantissa := decimal{digits: d.digits, point: d.point - exp}
	if whole, _ := mantissa.round(places); len(whole) > step {
		exp += step
		mantissa.point -= step
	}

	var after []token
	width := 0
	for _, t := range tokens[at+1:] {
		if t.kind == tokDigit {
			width++
		} else {
			after = append(after, t)
		}
	}
	mark, value := "E", strconv.Itoa(max(exp, -exp))
	switch {
	case exp < 0:
		mark = "E-"
	case tokens[at].text == "E+":
		mark = "E+"
	}
	if len(value) < width {
		value = strings.Repeat("0", width-len(value)) + value
	}
	out := formatDecimal(tokens[:at], mantissa) + mark + value
	for _, t := range after {
		out += t.text
	}

	return out
}

// fractionSlash is the index of the "/" of a fraction, or -1.
func fractionSlash(tokens []token) int {
	for i := 1; i+1 < len(tokens); i++ {
		if tokens[i].kind == tokSlash && tokens[i-1].kind == tokDigit &&
			(tokens[i+1].kind == tokDigit || tokens[i+1].kind == tokNumber) {
			return i
		}
	}

	return -1
}

// maxDenominatorPlaces bounds the search for a fraction: denominators up to 999.
const maxDenominatorPlaces = 3

// formatFraction writes x as a fraction, with a whole part when the format has
// places for one.
func formatFraction(tokens []token, slash int, x float64) string {
	top := slash // the first place of the numerator
	for top > 0 && tokens[top-1].kind == tokDigit {
		top--
	}
	end, fixed, isFixed := slash+1, 0, false
	for end < len(tokens) && (tokens[end].kind == tokNumber || tokens[end].kind == tokDigit) {
		isFixed = isFixed || tokens[end].kind == tokNumber
		if v, err := strconv.Atoi(tokens[end].text); err == nil && fixed < 1_000_000 {
			fixed = fixed*10 + v
		}
		end++
	}
	whole := false
	for _, t := range tokens[:top] {
		whole = whole || t.kind == tokDigit
	}

	value, _ := strconv.ParseFloat(strconv.FormatFloat(x, 'e', 14, 64), 64)
	ip, part := 0.0, value
	if whole {
		ip = math.Floor(value)
		part = value - ip
	}
	var num, den float64
	if isFixed && fixed > 0 {
		den = float64(fixed)
		num = math.Round(part * den)
	} else {
		limit := 1
		for range min(end-slash-1, maxDenominatorPlaces) {
			limit *= 10
		}
		best := math.Inf(1)
		for d := 1; d < limit; d++ {
			n := math.Round(part * float64(d))
			if miss := math.Abs(part - n/float64(d)); miss < best-1e-12 {
				best, num, den = miss, n, float64(d)
			}
		}
	}
	if whole && num >= den {
		ip, num = ip+1, num-den
	}

	var out strings.Builder
	written := false
	for i := 0; i < top; i++ {
		t := tokens[i]
		switch {
		case t.kind != tokDigit:
			out.WriteString(t.text)
		case !written:
			written = true
			if ip != 0 || num == 0 || t.text == "0" {
				out.WriteString(strconv.FormatFloat(ip, 'f', 0, 64))
			}
		}
	}
	numerator, denominator := strconv.FormatFloat(num, 'f', 0, 64), strconv.FormatFloat(den, 'f', 0, 64)
	numWidth, denWidth := slash-top, end-slash-1
	if whole && num == 0 {
		out.WriteString(strings.Repeat(" ", numWidth+denWidth+1))
	} else {
		out.WriteString(strings.Repeat(" ", max(numWidth-len(numerator), 0)))
		out.WriteString(numerator + "/" + denominator)
		out.WriteString(strings.Repeat(" ", max(denWidth-len(denominator), 0)))
	}
	for _, t := range tokens[end:] {
		out.WriteString(t.text)
	}

	return out.String()
}

// clock reports that a section shows a time only, of the day or elapsed: hours,
// minutes and seconds, and no day, month or year.
func (s *section) clock() bool {
	time := false
	for _, t := range s.tokens {
		switch {
		case t.kind == tokElapsed:
			time = true
		case t.kind != tokDate:
		case lower(t.text) == 'y' || lower(t.text) == 'd' || (lower(t.text) == 'm' && len(t.text) > 2):
			return false
		case lower(t.text) == 'h' || lower(t.text) == 's':
			time = true
		}
	}

	return time
}

// secondPlaces is how many decimals of a second a time shows, at most 3.
func (s *section) secondPlaces() int {
	for i, t := range s.tokens {
		if t.kind != tokPoint || i == 0 || (s.tokens[i-1].kind != tokElapsed && lower(s.tokens[i-1].text) != 's') {
			continue
		}
		places := 0
		for _, d := range s.tokens[i+1:] {
			if d.text != "0" || places == 3 {
				break
			}
			places++
		}

		return places
	}

	return 0
}

// formatClock writes a number of days as a time: the time of day, or with a
// bracketed first unit the time that has passed. It is rounded to the second, or
// to the decimals of a second the format shows; larger units are cut. It is the
// same in either date system. An "m" here is always a minute.
func formatClock(s *section, x float64, minus bool) string {
	places, halfDay, first := s.secondPlaces(), false, ""
	for _, t := range s.tokens {
		switch {
		case t.kind == tokElapsed && first == "":
			first = t.text[:1]
		case t.kind == tokDate && lower(t.text) == 'a':
			halfDay = true
		}
	}
	unit := math.Pow(10, float64(places))
	total := math.Floor(math.Abs(x)*86_400*unit + 0.5)
	seconds, fraction := math.Floor(total/unit), math.Mod(total, unit)
	ofDay := math.Mod(seconds, 86_400)

	number := func(v float64, width int) string {
		out := strconv.FormatFloat(v, 'f', 0, 64)
		if len(out) < width {
			out = strings.Repeat("0", width-len(out)) + out
		}

		return out
	}

	var out strings.Builder
	if minus {
		out.WriteByte('-')
	}
	point := false
	for _, t := range s.tokens {
		switch t.kind {
		case tokElapsed, tokDate:
			var v float64
			switch lower(t.text) {
			case 'h':
				v = math.Floor(seconds / 3600)
				if first != "h" {
					v = math.Mod(v, 24)
					if halfDay {
						v = math.Mod(v+11, 12) + 1
					}
				}
			case 'm':
				v = math.Floor(seconds / 60)
				if first != "m" {
					v = math.Mod(v, 60)
				}
			case 's':
				v = seconds
				if first != "s" {
					v = math.Mod(v, 60)
				}
			default: // AM/PM or A/P
				mark := "AM"
				if ofDay >= 43_200 {
					mark = "PM"
				}
				if len(t.text) == 3 {
					mark = mark[:1]
				}
				out.WriteString(mark)

				continue
			}
			out.WriteString(number(v, len(t.text)))
		case tokPoint:
			out.WriteByte('.')
			point = true
		case tokDigit:
			if point && places > 0 {
				out.WriteString(number(fraction, places))
				places = 0
			}
		default:
			out.WriteString(t.text)
		}
	}

	return out.String()
}

// generalNumber writes a finite number as a cell with no format shows it: at most
// 15 significant digits.
func generalNumber(x float64) string {
	x, err := strconv.ParseFloat(strconv.FormatFloat(x, 'e', 14, 64), 64)
	if err != nil {
		return ""
	}
	if abs := math.Abs(x); abs >= 1e15 || (abs != 0 && abs < 1e-9) {
		return strconv.FormatFloat(x, 'G', -1, 64)
	}

	return strconv.FormatFloat(x, 'f', -1, 64)
}
