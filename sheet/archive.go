package sheet

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"hash/crc32"
	"io"
	"strings"
	"time"
)

const (
	// maxTagBytes is the longest one XML tag may be. The XML decoder keeps a tag's
	// attributes as objects, many times the size of their text.
	maxTagBytes = 64 << 10
	// maxTextBytes is the longest stretch of text between two tags. The decoder
	// buffers such a stretch whole; a cell holds at most 32,767 characters.
	maxTextBytes = 1 << 20
	// maxDepth is the deepest elements may nest; the decoder keeps the open ones.
	maxDepth = 64
)

// oleMagic starts a compound file: an old .xls, or an encrypted package.
var oleMagic = []byte{0xD0, 0xCF, 0x11, 0xE0, 0xA1, 0xB1, 0x1A, 0xE1}

// archive is an opened workbook package.
type archive struct {
	parts    map[string]*zip.File // by lower-cased name
	limit    int64                // most bytes the parts may unpack to, together
	unpacked map[string]int64     // bytes really unpacked, by part
	deadline time.Time
}

// openArchive checks what the bytes are and lists their parts. Nothing is unpacked.
func openArchive(data []byte, limit int64, deadline time.Time) (*archive, error) {
	if bytes.HasPrefix(data, oleMagic) {
		if encryptedPackage(data) {
			return nil, ErrEncrypted
		}

		return nil, ErrUnsupportedFormat
	}
	if !bytes.HasPrefix(data, []byte("PK\x03\x04")) {
		return nil, ErrUnsupportedFormat
	}
	if TooManyParts(data) {
		return nil, ErrTooLarge
	}

	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, ErrCorrupt
	}

	a := &archive{
		parts:    make(map[string]*zip.File, len(zr.File)),
		limit:    limit,
		unpacked: map[string]int64{},
		deadline: deadline,
	}
	var declared uint64
	for _, f := range zr.File {
		size := f.UncompressedSize64
		if size > uint64(limit) || declared+size > uint64(limit) {
			return nil, ErrTooLarge
		}
		declared += size

		name := strings.ToLower(f.Name)
		if _, twice := a.parts[name]; twice {
			return nil, ErrCorrupt
		}
		a.parts[name] = f
	}
	if a.parts["xl/workbook.xml"] == nil {
		// Another kind of zip: a text document, a container of signed files.
		return nil, ErrUnsupportedFormat
	}

	return a, nil
}

// TooManyParts reports whether the bytes hold more archive entries than a workbook
// or any other Office document may have. It counts the entry headers, so it is told
// before a list of them is built.
func TooManyParts(data []byte) bool {
	return bytes.Count(data, []byte("PK\x01\x02")) > maxParts
}

// encryptedPackage reports whether a compound file has the directory entry of an
// encrypted Office package. Directory entries are 128 bytes, aligned as such, and
// hold the name in UTF-16, its length in bytes and the entry's type.
func encryptedPackage(data []byte) bool {
	const name = "EncryptedPackage"
	want := make([]byte, 0, 2*len(name)+2)
	for _, c := range []byte(name) {
		want = append(want, c, 0)
	}
	want = append(want, 0, 0)

	for off := 512; off+128 <= len(data); off += 128 {
		e := data[off : off+128]
		if bytes.HasPrefix(e, want) && int(binary.LittleEndian.Uint16(e[64:66])) == len(want) && e[66] == 2 {
			return true
		}
	}

	return false
}

func (a *archive) expired() bool { return time.Now().After(a.deadline) }

// partReader unpacks one part, counting what really comes out: the sizes the
// archive declares are not trusted.
type partReader struct {
	a    *archive
	name string
	src  io.Reader
	file *zip.File
	room int64 // bytes this part may still give
	n    int64
	crc  uint32

	run     int // bytes since the current tag or text began
	inTag   bool
	quoteCh byte
}

// open starts unpacking a part.
func (a *archive) open(name string) (*partReader, error) {
	f := a.parts[name]
	if f == nil || f.Flags&1 != 0 {
		return nil, ErrCorrupt
	}
	raw, err := f.OpenRaw()
	if err != nil {
		return nil, ErrCorrupt
	}

	var src io.Reader
	switch f.Method {
	case zip.Store:
		src = raw
	case zip.Deflate:
		src = flate.NewReader(raw)
	default:
		return nil, ErrCorrupt
	}

	room := a.limit
	for other, n := range a.unpacked {
		if other != name {
			room -= n
		}
	}

	return &partReader{a: a, name: name, src: src, file: f, room: room}, nil
}

func (p *partReader) Read(b []byte) (int, error) {
	if p.a.expired() {
		return 0, ErrTooLarge
	}

	n, err := p.src.Read(b)
	p.n += int64(n)
	p.a.unpacked[p.name] = p.n
	if p.n > p.room {
		return 0, ErrTooLarge
	}
	p.crc = crc32.Update(p.crc, crc32.IEEETable, b[:n])
	if !p.scan(b[:n]) {
		return 0, ErrTooLarge
	}
	switch {
	case errors.Is(err, io.EOF):
		if uint64(p.n) != p.file.UncompressedSize64 || (p.file.CRC32 != 0 && p.crc != p.file.CRC32) {
			return n, ErrCorrupt
		}

		return n, io.EOF
	case err != nil:
		return n, ErrCorrupt
	}

	return n, nil
}

// scan bounds the length of one tag and of one text run. A '<' always begins a tag
// (XML allows none inside an attribute), so the count is right at every tag.
func (p *partReader) scan(b []byte) bool {
	for i := 0; i < len(b); i++ {
		if !p.inTag {
			// Text: everything up to the next tag counts at once.
			next := bytes.IndexByte(b[i:], '<')
			if next < 0 {
				p.run += len(b) - i

				return p.run <= maxTextBytes
			}
			if p.run+next > maxTextBytes {
				return false
			}
			p.run, p.inTag, p.quoteCh = 0, true, 0
			i += next

			continue
		}

		p.run++
		switch c := b[i]; {
		case c == '<':
			p.run, p.quoteCh = 0, 0
		case p.quoteCh != 0:
			if c == p.quoteCh {
				p.quoteCh = 0
			}
		case c == '"' || c == '\'':
			p.quoteCh = c
		case c == '>':
			p.run, p.inTag = 0, false
		}
		if p.run > maxTagBytes {
			return false
		}
	}

	return true
}

// xmlVisitor receives the elements of a part, in order.
type xmlVisitor interface {
	start(el xml.StartElement) error
	end(name string) error
	text(data []byte)
}

// walk streams one part through the visitor.
func (a *archive) walk(name string, v xmlVisitor) error {
	p, err := a.open(name)
	if err != nil {
		return err
	}
	dec := xml.NewDecoder(p)

	depth := 0
	for n := 0; ; n++ {
		if n%1024 == 0 && a.expired() {
			return ErrTooLarge
		}

		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			if errors.Is(err, ErrTooLarge) {
				return ErrTooLarge
			}

			return ErrCorrupt
		}

		switch t := tok.(type) {
		case xml.StartElement:
			if depth++; depth > maxDepth {
				return ErrCorrupt
			}
			if err := v.start(t); err != nil {
				return err
			}
		case xml.EndElement:
			depth--
			if err := v.end(t.Name.Local); err != nil {
				return err
			}
		case xml.CharData:
			v.text(t)
		case xml.Directive:
			return ErrCorrupt
		}
	}
}

// attr returns the value of the attribute with that local name.
func attr(el xml.StartElement, name string) string {
	for _, a := range el.Attr {
		if a.Name.Local == name {
			return a.Value
		}
	}

	return ""
}
