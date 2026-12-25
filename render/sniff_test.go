package render

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"runtime"
	"strconv"
	"testing"

	"github.com/go-quicktest/qt"
)

// buildZip constructs an in-memory zip with the given entries, for testing the
// directory-listing-only OOXML disambiguation without needing a real Office file.
func buildZip(entries map[string]string) []byte {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range entries {
		w, _ := zw.Create(name)
		_, _ = w.Write([]byte(content))
	}
	_ = zw.Close()

	return buf.Bytes()
}

func TestSniffDocx(t *testing.T) {
	z := buildZip(map[string]string{
		"[Content_Types].xml": "<Types/>",
		"word/document.xml":   "<w:document/>",
	})
	qt.Assert(t, qt.Equals(Sniff(z), MimeDocx))
}

func TestSniffXlsx(t *testing.T) {
	z := buildZip(map[string]string{
		"[Content_Types].xml": "<Types/>",
		"xl/workbook.xml":     "<workbook/>",
	})
	qt.Assert(t, qt.Equals(Sniff(z), MimeXlsx))
}

func TestSniffPptx(t *testing.T) {
	z := buildZip(map[string]string{
		"[Content_Types].xml":  "<Types/>",
		"ppt/presentation.xml": "<presentation/>",
	})
	qt.Assert(t, qt.Equals(Sniff(z), MimePptx))
}

// A plain zip with no OOXML marker entry stays the generic application/zip — an
// ASiC-E container or an ordinary .zip must not be misidentified as an Office
// document.
func TestSniffPlainZipStaysGeneric(t *testing.T) {
	z := buildZip(map[string]string{"hello.txt": "just a zip, not an office document"})
	qt.Assert(t, qt.Equals(Sniff(z), "application/zip"))
}

// Non-zip content is unaffected by the OOXML disambiguation.
func TestSniffNonZipUnaffected(t *testing.T) {
	qt.Assert(t, qt.Equals(Sniff([]byte("plain text content")), "text/plain"))
	qt.Assert(t, qt.Equals(Sniff([]byte("%PDF-1.4\n")), "application/pdf"))
}

// manyEntries is a zip with a Word document's marker and then n empty entries.
func manyEntries(t *testing.T, n int) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	names := []string{"word/document.xml"}
	for i := range n {
		names = append(names, strconv.Itoa(i))
	}
	for _, name := range names {
		_, err := zw.CreateRaw(&zip.FileHeader{Name: name})
		qt.Assert(t, qt.IsNil(err))
	}
	qt.Assert(t, qt.IsNil(zw.Close()))

	return buf.Bytes()
}

// sniffCost is what one Sniff allocates.
func sniffCost(b []byte) (mime string, allocs, size uint64) {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	mime = Sniff(b)
	runtime.ReadMemStats(&after)

	return mime, after.Mallocs - before.Mallocs, after.TotalAlloc - before.TotalAlloc
}

// An archive of very many entries is not listed to find out its kind, whatever
// its closing record says about their number.
func TestSniffDoesNotListTooManyEntries(t *testing.T) {
	many := manyEntries(t, 70_000)

	// The closing record of an archive this size is the zip64 one; this copy has a
	// plain record only, which names one entry.
	lying := bytes.Clone(manyEntries(t, 20_000))
	end := lying[len(lying)-22:]
	binary.LittleEndian.PutUint16(end[8:], 1)
	binary.LittleEndian.PutUint16(end[10:], 1)

	for name, b := range map[string][]byte{"many": many, "lying record": lying} {
		mime, allocs, size := sniffCost(b)
		t.Logf("%s: %d bytes in, %d allocations, %d bytes allocated", name, len(b), allocs, size)
		qt.Check(t, qt.Equals(mime, "application/zip"), qt.Commentf("%s", name))
		qt.Check(t, qt.IsTrue(allocs < 100), qt.Commentf("%s: %d allocations", name, allocs))
		qt.Check(t, qt.IsTrue(size < 64<<10), qt.Commentf("%s: %d bytes", name, size))
	}
}

// A document with as many entries as the bound allows is still told apart.
func TestSniffAtTheEntryBound(t *testing.T) {
	qt.Assert(t, qt.Equals(Sniff(manyEntries(t, 9_999)), MimeDocx))
}
