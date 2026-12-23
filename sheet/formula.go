package sheet

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/xuri/excelize/v2"
)

// shiftFormula rewrites a shared formula for a cell dRow rows and dCol columns
// from the one that defines it: relative references move, references fixed with
// "$" stay. Text in quotes, quoted sheet names, bracketed names and function names
// are left as they are.
func shiftFormula(formula string, dRow, dCol int) string {
	var out strings.Builder
	afterColon := byte(0) // 'c' or 'r' when the previous token opened a whole-column or whole-row range

	for i := 0; i < len(formula); {
		switch c := formula[i]; c {
		case '"', '\'':
			// A doubled quote inside reads as two literals next to each other.
			end := strings.IndexByte(formula[i+1:], c)
			if end < 0 {
				out.WriteString(formula[i:])

				return out.String()
			}
			out.WriteString(formula[i : i+end+2])
			i += end + 2
		case '[':
			depth, j := 0, i
			for ; j < len(formula); j++ {
				if formula[j] == '[' {
					depth++
				} else if formula[j] == ']' {
					if depth--; depth == 0 {
						j++

						break
					}
				}
			}
			out.WriteString(formula[i:j])
			i = j
		default:
			j := i
			for j < len(formula) {
				r, n := utf8.DecodeRuneInString(formula[j:])
				if !nameRune(r) {
					break
				}
				j += n
			}
			if j == i {
				out.WriteByte(c)
				i++

				continue
			}

			token := formula[i:j]
			var follows byte
			if j < len(formula) {
				follows = formula[j]
			}
			opens := byte(0)
			switch {
			case follows == '(' || follows == '!': // a function or a sheet name
			case isCellRef(token):
				token = shiftRef(token, dRow, dCol)
			case follows == ':' && isColumnRef(token):
				token, opens = shiftColumn(token, dCol), 'c'
			case follows == ':' && isRowRef(token):
				token, opens = shiftRow(token, dRow), 'r'
			case afterColon == 'c' && isColumnRef(token):
				token = shiftColumn(token, dCol)
			case afterColon == 'r' && isRowRef(token):
				token = shiftRow(token, dRow)
			}
			afterColon = opens
			out.WriteString(token)
			i = j
		}
	}

	return out.String()
}

func nameRune(r rune) bool {
	return r == '_' || r == '.' || r == '$' || r == '\\' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

// splitRef splits a token into its letters and digits, each with whether it is
// fixed by "$"; ok is false when the token has another shape.
func splitRef(token string) (colFixed bool, letters string, rowFixed bool, digits string, ok bool) {
	i := 0
	if i < len(token) && token[i] == '$' {
		colFixed, i = true, i+1
	}
	start := i
	for i < len(token) && (token[i]|0x20) >= 'a' && (token[i]|0x20) <= 'z' {
		i++
	}
	letters = token[start:i]
	if i < len(token) && token[i] == '$' {
		rowFixed, i = true, i+1
	}
	start = i
	for i < len(token) && token[i] >= '0' && token[i] <= '9' {
		i++
	}
	digits = token[start:i]

	return colFixed, letters, rowFixed, digits, i == len(token) && len(letters) <= 3 && len(digits) <= 7
}

func isCellRef(token string) bool {
	_, letters, _, digits, ok := splitRef(token)

	return ok && letters != "" && digits != ""
}

func isColumnRef(token string) bool {
	_, letters, rowFixed, digits, ok := splitRef(token)

	return ok && letters != "" && digits == "" && !rowFixed
}

// isRowRef accepts "5" and "$5"; the "$" of the second reads as a column's.
func isRowRef(token string) bool {
	_, letters, _, digits, ok := splitRef(token)

	return ok && letters == "" && digits != ""
}

const badRef = "#REF!"

func shiftColumn(token string, dCol int) string {
	if strings.HasPrefix(token, "$") {
		return token
	}
	n, err := excelize.ColumnNameToNumber(token)
	if err != nil {
		return token
	}
	name, err := excelize.ColumnNumberToName(n + dCol)
	if err != nil {
		return badRef
	}

	return name
}

func shiftRow(token string, dRow int) string {
	if strings.HasPrefix(token, "$") {
		return token
	}
	n, err := strconv.Atoi(token)
	if err != nil {
		return token
	}
	if n += dRow; n < 1 || n > excelize.TotalRows {
		return badRef
	}

	return strconv.Itoa(n)
}

func shiftRef(token string, dRow, dCol int) string {
	colFixed, letters, rowFixed, digits, _ := splitRef(token)
	if colFixed {
		letters = "$" + letters
	}
	col := shiftColumn(letters, dCol)
	if rowFixed {
		digits = "$" + digits
	}
	r := shiftRow(digits, dRow)
	if col == badRef || r == badRef {
		return badRef
	}

	return col + r
}
