package render

import (
	"strings"
	"testing"

	"github.com/go-quicktest/qt"
)

// A web page saved as one file is told from plain text by the header it opens with.
func TestSniffSavedWebPage(t *testing.T) {
	const related = "MIME-Version: 1.0\r\n" +
		"Content-Type: multipart/related;\r\n" +
		"\ttype=\"text/html\";\r\n" +
		"\tboundary=\"----part\"\r\n\r\n" +
		"------part\r\nContent-Type: text/html\r\n\r\n<html></html>\r\n"

	cases := map[string]string{
		"an export with a date first": "Date: Tue, 1 Jan 2030 10:00:00 +0000 (UTC)\r\n" +
			"Message-ID: <1.2@example>\r\nSubject: Exported page\r\n" + related,
		"header names in any case": "mime-VERSION: 1.0\r\nCONTENT-type: Multipart/Related; boundary=x\r\n\r\n",
		"a folded content type":    "MIME-Version: 1.0\r\nContent-Type:\r\n multipart/related; boundary=x\r\n\r\n",
		"line feeds alone":         strings.ReplaceAll(related, "\r\n", "\n"),
		"a byte order mark":        "\ufeff" + related,
		"a mailbox separator line": "From - Tue Jan 01 10:00:00 2030\r\n" + related,
		"saved by a browser": "From: <Saved by Blink>\r\n" +
			"Snapshot-Content-Location: https://example.com/\r\nSubject: A page\r\n" + related,
		"a browser's header longer than what is read": "From: <Saved by Blink>\r\n" +
			"Snapshot-Content-Location: https://example.com/" + strings.Repeat("a", 600) + "\r\n" + related,
		"the location line first":     "Snapshot-Content-Location: https://example.com/\r\n" + related,
		"one html part, no multipart": "MIME-Version: 1.0\r\nContent-Type: text/html; charset=utf-8\r\n\r\n<html></html>\r\n",
		"another multipart with an html part": "MIME-Version: 1.0\r\n" +
			"Content-Type: multipart/mixed; boundary=x\r\n\r\n--x\r\nContent-Type: text/html\r\n\r\n<p>a</p>\r\n",
	}
	for name, content := range cases {
		qt.Check(t, qt.Equals(Sniff([]byte(content)), "multipart/related"), qt.Commentf("%s", name))
	}
}

// Text that only mentions those words stays text.
func TestSniffTextAboutSavedPagesStaysText(t *testing.T) {
	const words = "MIME-Version: 1.0\nContent-Type: multipart/related\n"

	cases := map[string]string{
		"after a sentence":          "How a saved page begins:\n\n" + words,
		"after a blank line":        "Subject: notes\n\n" + words,
		"after a line of prose":     "Note: read this\nit starts so\n" + words,
		"a sentence that says From": "From the start, this is a note.\nNothing more.\n",
		"a plain text message":      "MIME-Version: 1.0\nContent-Type: text/plain\n\nContent-Type: text/html\n",
		"a text multipart":          "MIME-Version: 1.0\nContent-Type: multipart/mixed; boundary=x\n\n--x\nContent-Type: text/plain\n\nhi\n",
		"no MIME-Version":           "Content-Type: multipart/related\n\n",
		"beyond what is read":       "Subject: " + strings.Repeat("a", 600) + "\n" + words,
	}
	for name, content := range cases {
		qt.Check(t, qt.Equals(Sniff([]byte(content)), "text/plain"), qt.Commentf("%s", name))
	}
}
