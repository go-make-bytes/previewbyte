package render

import (
	"bytes"
	"strings"
)

// A web page saved as a single file (MHTML) opens with a mail-style header and
// then holds the page's parts. The content sniffer calls it plain text, and the
// text backend would show its source where a person expects the page. Sniff
// reports it under its own media type instead, which no backend serves.
const mimeSavedWebPage = "multipart/related"

// sniffLen is how many of the first bytes the content sniffer looks at; telling a
// saved web page apart reads no more.
const sniffLen = 512

// headerField is one field of a mail-style header, name and value in lower case.
type headerField struct{ name, value string }

// isSavedWebPage reports whether text opens with the header of a saved web page: a
// field only a browser writes when it saves a page, or MIME-Version with a content
// type that is multipart/related or text/html, or that is another multipart with a
// text/html part. The header has to be the very start of the file, so a text that
// only mentions these words further down stays text.
func isSavedWebPage(b []byte) bool {
	if len(b) > sniffLen {
		b = b[:sniffLen]
	}
	b = bytes.TrimPrefix(b, []byte("\ufeff"))
	lines := strings.Split(string(bytes.TrimLeft(b, "\r\n")), "\n")

	// The separator line of a mailbox file is not a field.
	if strings.HasPrefix(lines[0], "From ") {
		lines = lines[1:]
	}

	fields, body := splitHeader(lines)

	versioned, contentType := false, ""
	for _, f := range fields {
		switch f.name {
		case "snapshot-content-location":
			return true
		case "from":
			// "<Saved by Blink>" and the like; such a header can be longer than
			// the bytes looked at, before it gets to its content type.
			if strings.HasPrefix(f.value, "<saved by ") {
				return true
			}
		case "mime-version":
			versioned = true
		case "content-type":
			contentType = f.value
		}
	}
	if !versioned {
		return false
	}

	mediaType, _, _ := strings.Cut(contentType, ";")
	mediaType = strings.TrimSpace(mediaType)
	if mediaType == mimeSavedWebPage || mediaType == "text/html" {
		return true
	}
	if !strings.HasPrefix(mediaType, "multipart/") {
		return false
	}

	for _, line := range body {
		name, value, ok := strings.Cut(strings.ToLower(line), ":")
		if ok && name == "content-type" && strings.HasPrefix(strings.TrimSpace(value), "text/html") {
			return true
		}
	}

	return false
}

// splitHeader reads the header fields the lines start with, joining folded lines,
// and returns them with the lines after the blank line that ends the header. It
// stops at the first line that is neither a field nor the continuation of one.
func splitHeader(lines []string) (fields []headerField, body []string) {
	for i, line := range lines {
		line = strings.ToLower(strings.TrimRight(line, "\r"))
		if line == "" {
			return fields, lines[i+1:]
		}
		if line[0] == ' ' || line[0] == '\t' {
			if len(fields) == 0 {
				break
			}
			last := &fields[len(fields)-1]
			last.value = strings.TrimSpace(last.value + " " + strings.TrimSpace(line))

			continue
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok || name == "" || strings.ContainsAny(name, " \t") {
			break
		}
		fields = append(fields, headerField{name: name, value: strings.TrimSpace(value)})
	}

	return fields, nil
}
