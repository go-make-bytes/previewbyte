package routes

// Manifest is the preview manifest: the page list with per-page dimensions and the
// inert references the caller fetches, plus the text-layer reference. Every
// reference points back to this service; the bytes are images and text only.
type Manifest struct {
	PreviewID    string    `json:"previewId"`
	DocumentID   string    `json:"documentId"`
	Format       string    `json:"format"`
	PageCount    int       `json:"pageCount"`
	Pages        []PageRef `json:"pages"`
	TextLayerRef string    `json:"textLayerRef,omitempty"`
	Renderable   bool      `json:"renderable"`
	ExpiresAt    string    `json:"expiresAt,omitempty"`
}

// PageRef is one page in the manifest: its rendered pixel size and the reference
// to fetch the inert page image.
type PageRef struct {
	Index    int    `json:"index"`
	Width    int    `json:"width"`
	Height   int    `json:"height"`
	ImageRef string `json:"imageRef"`
}

// NotRenderable is the typed result for a document that cannot be previewed (the
// caller shows "download to review"); it is never an error the UI must guess at.
//
// The by-value render route has no document id, so the field is left out there.
type NotRenderable struct {
	DocumentID string `json:"documentId,omitempty"`
	Renderable bool   `json:"renderable"` // always false
	Reason     string `json:"reason"`
	Mime       string `json:"mime"`
}

// NotReadable is the typed result of the sheet route for a file it cannot read.
type NotReadable struct {
	Readable bool   `json:"readable"` // always false
	Reason   string `json:"reason"`
	Mime     string `json:"mime"`
}

// RenderedPages is the answer of the by-value render route: the document's page
// count and the pictures of the asked pages. A window that starts past the last
// page has no pages (an empty list, never null).
type RenderedPages struct {
	Renderable bool           `json:"renderable"` // always true
	PageCount  int            `json:"pageCount"`
	From       int            `json:"from"`
	Pages      []RenderedPage `json:"pages"`
}

// RenderedPage is one rendered page: its one-based number in the document, its
// pixel size, the media type of its picture and the picture itself, base64.
type RenderedPage struct {
	Number int    `json:"number"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	Mime   string `json:"mime"`
	Data   string `json:"data"`
}

// TextLayer is the extracted plain-text layer, one entry per page, for screen
// readers and search.
type TextLayer struct {
	DocumentID string   `json:"documentId"`
	Pages      []string `json:"pages"`
}
