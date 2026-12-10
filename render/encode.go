package render

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
)

// The image formats a rendered page can be encoded to.
const (
	FormatPNG  = "png"
	FormatJPEG = "jpeg"
)

// jpegQuality is the JPEG encoder quality used for every page: sharp enough to
// read small print, small enough to send on.
const jpegQuality = 85

// PageOptions tunes a multi-page render. The zero value renders at the configured
// width as PNG, exactly like a single-page render.
type PageOptions struct {
	// MaxWidth is a further bound on a page's pixel width. It can only lower the
	// configured maximum width, never raise it; zero or less leaves the configured
	// maximum in force.
	MaxWidth int
	// Format is FormatPNG (also the meaning of the empty string) or FormatJPEG.
	Format string
}

// width returns the effective width bound: the configured maximum, lowered to the
// caller's bound when that is smaller.
func (o PageOptions) width(configured int) int {
	if o.MaxWidth > 0 && (configured <= 0 || o.MaxWidth < configured) {
		return o.MaxWidth
	}

	return configured
}

// Pages is a window of rendered pages out of a document: the whole document's page
// count (so a caller can ask for the next window) and the images that exist inside
// the asked window. A window that starts past the last page holds no images.
type Pages struct {
	PageCount int
	// First is the zero-based index of Images[0].
	First  int
	Images []Image
}

// encodeImage encodes a rendered page to the asked format and returns the bytes and
// their media type. The caller never receives the original byte stream of an input
// file, only what Go's own encoders produce from the decoded pixels.
func encodeImage(img image.Image, format string) ([]byte, string, error) {
	var buf bytes.Buffer

	switch format {
	case "", FormatPNG:
		if err := png.Encode(&buf, img); err != nil {
			return nil, "", fmt.Errorf("encode page image: %w", err)
		}

		return buf.Bytes(), "image/png", nil
	case FormatJPEG:
		if err := jpeg.Encode(&buf, flatten(img), &jpeg.Options{Quality: jpegQuality}); err != nil {
			return nil, "", fmt.Errorf("encode page image: %w", err)
		}

		return buf.Bytes(), "image/jpeg", nil
	default:
		return nil, "", fmt.Errorf("encode page image: unknown format %q", format)
	}
}

// flatten composites an image with transparency onto white, since JPEG has no alpha
// channel and the encoder would otherwise turn transparent pixels black. An image
// with no transparent pixel is returned as it is.
func flatten(img image.Image) image.Image {
	if o, ok := img.(interface{ Opaque() bool }); ok && o.Opaque() {
		return img
	}

	b := img.Bounds()
	dst := image.NewRGBA(b)
	draw.Draw(dst, b, image.NewUniform(color.White), image.Point{}, draw.Src)
	draw.Draw(dst, b, img, b.Min, draw.Over)

	return dst
}
