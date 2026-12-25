// Package previewbyte is the document preview/render service: it turns a document
// into a safe, review-only rendering — inert per-page images plus an optional
// plain-text layer — so a person can read a document before they sign or send it.
//
// It is the one place in the platform that opens untrusted document bytes, so its
// whole reason to exist is to do that dangerous, complex job once behind hard
// isolation, instead of every product rendering inline. The parser runs inside a
// memory-isolated WebAssembly runtime; the container around it adds no egress, a
// read-only filesystem, and resource caps.
//
// It holds no durable data (the document source owns the bytes) and no signing
// crypto. It reads the source on behalf of the user via token exchange, so it can
// only ever see documents the caller could see. Cross-cutting concerns (logging
// with redaction, tracing, correlation) are installed once by the shared
// platform-kit and are never wired per-service.
package previewbyte

import (
	"fmt"

	"azugo.io/azugo"
	"azugo.io/azugo/server"
	"github.com/spf13/cobra"

	"github.com/gmb-lib/go-authbyte/authclient"
	"github.com/gmb-lib/go-platform-kit/platform"
	"github.com/gmb-lib/go-sec-events/secevents"

	"github.com/go-make-bytes/previewbyte/clients"
	"github.com/go-make-bytes/previewbyte/render"
	"github.com/go-make-bytes/previewbyte/sheet"
)

// App is the preview/render application container.
type App struct {
	*azugo.App

	config *Configuration

	// Inbound service authentication (DPoP). The caller is the backend-for-frontend,
	// presenting a service token for this service's audience and reading on behalf
	// of the user.
	authClient *authclient.Client
	authMW     azugo.RequestHandlerFunc

	// Outbound DPoP service client — reads the source on behalf of the user via
	// token exchange. Nil until a document source is configured.
	outboundClient *authclient.Client

	// documents reads document metadata and content on behalf of the user. Nil until
	// a document source is configured; the by-reference routes then report not-ready.
	documents *clients.Documents

	// renderer turns document bytes into an inert preview inside the isolated
	// WebAssembly runtime. Always present after init.
	renderer render.Renderer

	// sheets reads workbooks sent by value. Always present after init.
	sheets *sheet.Reader

	// secEvents emits NIS2-audit security events for previewbyte's own inbound
	// boundary (e.g. a scope denial) — the platform-standard LogSink, ships via the
	// existing log pipeline to the SIEM. Always present after init.
	secEvents *secevents.Emitter
}

// New constructs the application.
func New(cmd *cobra.Command, version string) (*App, error) {
	return newApp(cmd, version, true)
}

// newApp constructs the application. With startRenderer false no renderer is
// started, for a caller that injects its own: starting one compiles the whole
// WebAssembly engine.
func newApp(cmd *cobra.Command, version string, startRenderer bool) (*App, error) {
	config := NewConfiguration()

	a, err := server.New(cmd, server.Options{
		AppName:       "Document preview/render service (previewbyte)",
		AppVer:        version,
		Configuration: config,
	})
	if err != nil {
		return nil, err
	}

	app := &App{App: a, config: config}
	if err := app.init(startRenderer); err != nil {
		return nil, err
	}

	return app, nil
}

func (a *App) init(startRenderer bool) error {
	cfg := a.config

	// Platform glue FIRST: logging + redaction, tracing, correlation.
	if err := platform.Setup(a.App, platform.Options{Config: cfg.BaseConfiguration}); err != nil {
		return err
	}

	var err error

	// Inbound service authentication (DPoP): callers present svc:preview service
	// tokens (the delegated on-behalf tokens included).

	a.authClient, err = authclient.New(cfg.Auth)
	if err != nil {
		return fmt.Errorf("previewbyte: auth client: %w", err)
	}
	a.authMW = a.authClient.Authenticate()

	// NIS2-audit emitter (always on — the platform-standard control every backend
	// service carries; LogSink needs nothing beyond the request logger already
	// installed by platform.Setup above, so this adds no new infrastructure).
	a.secEvents = secevents.NewEmitter(secevents.NewLogSink())

	// The workbook reader: pure Go, no engine to start.
	sheets := cfg.SheetConfig()
	sheets.OnStuck = func() {
		a.Log().Error("a workbook reading is running long past its time; not ready until it returns")
	}
	a.sheets = sheet.NewReader(sheets)

	// Outbound DPoP service client — reads the source on behalf of the user.
	if cfg.OutboundEnabled() {
		a.outboundClient, err = authclient.New(cfg.OutboundAuthClientConfig())
		if err != nil {
			return fmt.Errorf("previewbyte: outbound auth client: %w", err)
		}
	}

	// Document source (bytes + metadata read on behalf of the user).
	if cfg.DocumentEnabled() {
		a.documents = clients.NewDocuments(a.outboundClient, cfg.DocumentBaseURL, cfg.DocumentAudience)
	} else {
		a.Log().Warn("no document base URL set (DOCUMENT_BASE_URL) — the by-reference preview will report not-ready until it is configured")
	}

	// The renderer: PDFium (a pool of WebAssembly instances) for PDF, plus the
	// stdlib-backed image and text backends, dispatched by sniffed MIME. Only the
	// PDF path opens a document inside the WASM sandbox; a parser fault there fails
	// one job. The image/text backends carry no untrusted-parser risk beyond what
	// the platform already trusts (stdlib image decoders; our own vendored font).
	// When OFFICE_CONVERTER_URL is set, a fourth backend converts Office documents
	// to PDF via that converter and delegates rendering to the same PDF path; when
	// it's unset, Office MIME types are simply absent from what this instance can
	// preview — no failure mode, the same as any other unconfigured type.
	if !startRenderer {
		return nil
	}
	a.renderer, err = render.NewDispatch(cfg.RenderConfig())
	if err != nil {
		return fmt.Errorf("previewbyte: renderer: %w", err)
	}

	return nil
}

// Stop stops the server, waiting for the requests in flight, then releases the
// renderer pool they render with.
func (a *App) Stop() {
	a.App.Stop()
	if a.renderer != nil {
		a.renderer.Close()
	}
}

// Config returns the loaded configuration.
func (a *App) Config() *Configuration {
	if a.config == nil || !a.config.Ready() {
		panic("configuration is not loaded")
	}

	return a.config
}

// AuthMiddleware returns the inbound service-authentication middleware.
func (a *App) AuthMiddleware() azugo.RequestHandlerFunc { return a.authMW }

// Documents returns the document-source client (nil until a source is configured).
func (a *App) Documents() *clients.Documents { return a.documents }

// Renderer returns the preview renderer.
func (a *App) Renderer() render.Renderer { return a.renderer }

// Sheets returns the workbook reader.
func (a *App) Sheets() *sheet.Reader { return a.sheets }

// SetSheets injects the workbook reader (test use only).
func (a *App) SetSheets(r *sheet.Reader) { a.sheets = r }

// SecEvents returns the NIS2-audit security-event emitter.
func (a *App) SecEvents() *secevents.Emitter { return a.secEvents }

// SetSecEvents overrides the security-event emitter (test use only).
func (a *App) SetSecEvents(e *secevents.Emitter) { a.secEvents = e }

// SetAuthMiddleware overrides the inbound auth middleware (test use only).
func (a *App) SetAuthMiddleware(mw azugo.RequestHandlerFunc) { a.authMW = mw }

// SetDocuments injects the document-source client (test use only).
func (a *App) SetDocuments(d *clients.Documents) { a.documents = d }

// SetRenderer injects the renderer (test use only).
func (a *App) SetRenderer(r render.Renderer) { a.renderer = r }
