# Changelog

Notable changes to this service, newest first, per release. This file is written for whoever
runs the service or integrates against it.

## v0.4.3

### Fixed

- **One request that goes away no longer costs the others their sign-in.** When the request that
  was fetching the authorization server's signing keys was cut off, the others could be answered `503` for up to 30
  seconds. The fetch now goes on without it, for 10 seconds at most.

### Changed

- **The first answer to a token without a one-time value is no longer logged as a warning.** Those lines said
  `request error` for the normal start of a call; they are now at debug. An alert that counts them has to go.
- go-authbyte v0.58.0 (was v0.55.0), go-sec-events v1.6.0.

## v0.4.2

### Security

- **A refused request is no longer written into the log.** A request the server refuses before it is routed (a space in
  its target, a header without a colon, a bad `Content-Length` and the like) was logged with its raw bytes: query,
  referrer, `Cookie` and `Authorization` included. That text now reads `[REDACTED]`.
  **What to do:** logs already written still hold it. Look for `error when reading request headers` and `contents:`,
  remove those lines or restrict who reads them, and treat tokens and cookies found there as exposed.

### Changed

- **go-platform-kit v1.20.0** (was v1.18.0).
- **The query of a request is no longer in the request log:** the access line and `url.full` carry the path alone, there
  is no `url.query`, and the referrer keeps its origin and path only. A dashboard or a search that reads a query from the
  request log finds nothing. Requests are handled as before, and traces are unchanged.
- **The start waits for secret files that are not there yet.** Every file named by a `<NAME>_FILE` variable has to exist
  and hold something before the configuration is read, for 30 seconds at most; `SECRET_FILE_WAIT` changes it and `0`
  turns it off. The variables waited for are named on standard error. A file that never comes is read as not set, as
  before, only half a minute later, so a deployment that only looks whether the container runs learns of a missing
  secret later. The `health` command never waits.

## v0.4.1

### Fixed

- **A document over 16 MiB has a preview.** Its manifest, page and text routes answered `502`, though `INPUT_MAX_BYTES`
  allows 64 MiB by default. The bytes are now read up to `INPUT_MAX_BYTES`; a longer document is `too_large`, and one
  that ends before its declared length is `502`. The documents held at once are
  bounded by `INPUT_HELD_MAX_BYTES` (new; twice `INPUT_MAX_BYTES` by default, and the service does not start with less
  than `INPUT_MAX_BYTES`); a request whose document does not fit waits up to `RENDER_TIMEOUT` and is then `503`
  `err:preview:busy`. Size the memory limit of the container for about twice that budget, and the rendering over it.
- **A render under way at a stop is finished.** The renderer was closed before the server, so it failed at
  every deployment.
- **Telling an archive's type no longer lists an archive of any size.** A zip of very many tiny entries, up to
  `INPUT_MAX_BYTES`, made the service build a list of all of them before answering. Above 10,000 entries (the bound the
  workbook reading already has) the archive is not listed: it is `application/zip`, answered `unsupported_format`, or
  `too_large` above the size cap. An Office document with more entries than that is no longer previewed. Nothing to do.
- **A web page saved as one file (MHTML) is no longer shown as its source.** Whatever its name, it was taken for plain
  text, and the preview showed its mail-style header and markup. It is now `multipart/related`, answered
  `unsupported_format` by the manifest, page, text and by-value render routes. The same answer goes to an e-mail message
  saved as a file when its content is HTML. Nothing to do.

### Changed

- **go-platform-kit v1.18.0.** In a logged address the values of `state`, `code`, `nonce`, `ticket`, tokens and other
  sign-in parameters read `[REDACTED]`; their names stay.
  A request's trace no longer carries the caller's address; the request log keeps it (`source.ip`).
- **go-authbyte v0.55.0** (was v0.54.0) and **go-platform-kit v1.16.1** (was v1.16.0): the API takes only a token typed as
  an access token (`at+jwt`; authbyte types its own so since v0.3.0) and refuses any other with `401`. While the
  authorization server's keys cannot be fetched, a request is answered `503`, no longer `401`. A client error with no
  title of its own carries its status's name instead of "Internal server error".

## v0.4.0

### Fixed

- An Office document's conversion request could read values of a later request after its own had been answered.

### Changed

- **Azugo v0.53.2** (was v0.50.2), with go-platform-kit v1.16.0 and go-authbyte v0.54.0. Behind a proxy, forwarded
  values (`X-Forwarded-For`, `-Host`, `-Proto`) are taken from the nearest `REVERSE_PROXY_LIMIT` proxies only
  (default 1): a deployment with more than one proxy in front must set it, and `0` now means none (it meant no limit).
  A proxy listed by address in `REVERSE_PROXY_TRUSTED_IPS` stays trusted after the client's address is read.
- **The trace span of an outgoing call is named by its method alone** (`GET`, was `HTTP GET`): a filter or dashboard
  that names the old form needs the new one.
- A request line that carries a fragment (`/path#part`) is refused with `400` before any handler runs.

## v0.3.0

### Added

- **`POST /api/v1/sheets`: read a workbook as text.** The request body is the bytes of an `.xlsx` or `.xlsm` file (up to `INPUT_MAX_BYTES`); it needs `preview:read`, no subject token and no document source. It answers the sheets (number, name, hidden, rows, columns) and a window of rows of one sheet, each cell with its text as shown (numbers rounded in decimal, half away from zero), its stored value when that differs, and its formula. What a person does not see is marked: `hidden` on a row, `hiddenColumns` on the answer, `hidden` on a value under a merged range or one its format shows nothing of; a formula with no stored result has `noResult`. Query: `sheet` (default 1), `from` (default 1), `count` (1 to 500, default 200), `maxBytes` (4096 to 1048576, default 262144); `next` says which row to ask from next. A file it cannot read answers `200 {readable: false, reason, mime}` with `unsupported_format`, `encrypted`, `corrupt` or `too_large`; too many readings at once is `503` `err:preview:busy`. Nothing is calculated, fetched or run.
- **Settings** `SHEET_MAX_UNPACKED_BYTES` (default 128 MiB), `SHEET_POOL_SIZE` (default 1), `SHEET_WAIT` (default 3s) and `SHEET_TIMEOUT` (default 8s), checked at start. `/readyz` also answers `503` while a workbook reading runs more than 30 seconds past its time. No change is needed to start the service; with the defaults, allow up to about 350 MiB of memory for a reading on top of what the service uses at rest.

### Changed

- **go-authbyte v0.50.0** (was v0.46.0): the proof check honours `X-Forwarded-Proto` and `X-Forwarded-Host` only from a proxy the service trusts (`REVERSE_PROXY_TRUSTED_IPS`, judged on the connection's own peer). A deployment behind a TLS-ending proxy must list that proxy there, or bound calls are refused with `invalid_dpop_proof`. golang.org/x/net v0.64.0 and golang.org/x/crypto v0.60.0. Built with Go 1.27.5.

## v0.2.0

A new route: **render by value**. A service that already holds a file's bytes can send them and get the page
pictures back, without a document source and without the person's token. The by-reference routes, the
configuration and the database do not change.

### Added

- **`POST /api/v1/renders`.** The request body is the file's bytes (`application/octet-stream`). It needs the same
  `preview:read` scope as every `/api/v1` route (a denial emits the same `authz.denied` security event), but no
  subject token, and it reads no document source, so it works with `DOCUMENT_BASE_URL` unset. Query values:
  `from` (the first page, from 1, default 1), `count` (1 to 10, default 4), `format` (`png`, the default, or
  `jpeg` at quality 85) and `maxWidth` (1 up to `RENDER_MAX_WIDTH`, default `RENDER_MAX_WIDTH`); any other value
  answers `400` `err:preview:invalid`. It answers `200 {renderable: true, pageCount, from, pages: [{number, width,
  height, mime, data}]}` with `data` the base64 picture and `number` the one-based page number; a `from` past the
  last page answers `pages: []`. A file that cannot be rendered answers `200 {renderable: false, reason, mime}`
  exactly as the preview manifest does (`unsupported_format`, `too_large`, `too_many_pages`), a file with no bytes
  as `unsupported_format`.
- **Only the asked pages are rendered.** The document is opened once and its page count is checked against
  `RENDER_MAX_PAGES` as a whole, but only the pages in the window are rasterized.

### Fixed

These limits were claimed before but not all enforced; the new route makes them reachable with any caller's file.

- **The render timeout now stops a render.** `RENDER_TIMEOUT` used to bound only the wait for a free engine
  instance. A document that runs past it in the engine is now interrupted, its instance killed and the pool given a
  fresh worker; the result is the typed not-renderable `render_timeout` (`415` with that reason on the page and text
  routes). The wait for an instance that ends without one is `503` `err:preview:busy` (it was a bare `500`).
- **A memory cap on the sandbox.** Each WebAssembly instance is limited to 1 GiB of linear memory, and it no longer
  gets the host's filesystem mounted (the library's default); a document is handed over as bytes in memory.
- **A pixel budget per page.** Only the width was bounded, so a page 595 points wide and 14,400 tall rendered at
  about 1240 x 30,000 pixels. A rendered page is now at most 8,000,000 pixels and 16,384 on a side: a taller PDF page
  is rendered at a lower resolution, an image is scaled down. The page sizes the manifest reports follow it. A very
  tall, narrow image no longer fails the JPEG encoder with a `500`.
- **Image decodes are bounded.** At most `RENDER_POOL_SIZE` images are decoded at once; one that cannot get a slot
  within `RENDER_TIMEOUT` is `503` `err:preview:busy`.

### Changed

- **The request-body limit of this route is `INPUT_MAX_BYTES`** (default 64 MiB), where the framework's limit for
  every other route stays at 4 MiB. A body above it answers `413` before any of it is parsed. Size the container's
  memory for it: the body is held in memory while it renders.
- The not-renderable result no longer carries an empty `documentId` where it has no document (the by-value route);
  on the by-reference routes it is unchanged.
- `Renderer` has a new method, `RenderPages`; a program that embeds the `render` package with its own renderer must
  implement it.

## v0.1.3

A security release. A token exchanged on a caller's behalf is no longer reused for a different token of the same
person, and **the service now builds with Go 1.27.3**. Nothing about the API, the configuration or the database
changes.

### Security

- **The authentication library moves to `go-authbyte` v0.31.1.** It caches a token exchanged on a caller's behalf
  under the caller's own token, not under the person alone, and stops reusing it once that token has expired.
  Before, a person whose token was renewed with different claims (another organisation, a stronger sign-in) could
  have this service's onward calls carried for a few minutes by the token exchanged for the earlier one. Nothing to
  configure; one more exchange per renewed token.
- **Go 1.27.3** (was 1.27.2), in `go.mod` and as the image's default build toolchain (`ARG GO_VERSION` in the
  `Dockerfile`). Go 1.27.3 fixes GO-2026-6809 in `crypto/x509`, which code making TLS calls reaches. **Rebuild the
  image to pick the fix up.**

### Changed

- **Libraries:** azugo → v0.40.1, `fasthttp` → v1.76.0, `valkey-go` → v1.0.79, `go-jose` → v4.1.6, `go-pdfium` → v1.21.4,
  plus their indirect modules.
- **Go 1.27.4 and azugo v0.50.2** (go-authbyte v0.46.0, go-platform-kit v1.13.0, go-sec-events v1.3.0), in `go.mod`
  and as the image's default build toolchain (`ARG GO_VERSION` in the `Dockerfile`). **Rebuild the image to pick
  them up.** Request bodies the framework reads are held to its limit (413 over 4 MiB); this service's routes take
  no request body, so nothing changes for callers.

## v0.1.2

A security release. **The service now builds with Go 1.27.2**, and its libraries move to their Go
1.27.2 releases. Nothing about the API, the configuration or the database changes.

### Changed

- **Go 1.27.2** (was 1.27.0), both in `go.mod` and as the image's default build toolchain
  (`ARG GO_VERSION` in the `Dockerfile`). Go 1.27.2 and `golang.org/x/net` v0.60.0 fix
  vulnerabilities that this service's code reaches under 1.27.0: `govulncheck` found nine it calls,
  GO-2026-6603, -6605, -6607, -6608, -6610, -6611, -6612, -6613 and -6617, in `net/http`,
  `crypto/tls`, `mime/multipart` and `golang.org/x/net`. Under the new set it finds none. **Rebuild
  the image to pick the fixes up**; an image built before this change still carries them.
- **Libraries:** `go-authbyte` → v0.29.1 (from v0.23.1), `go-platform-kit` → v1.11.4,
  `go-sec-events` → v1.2.2, azugo → v0.40.0, `fasthttp` → v1.75.0, `golang.org/x/image` → v0.47.0,
  plus 38 indirect modules with them. The go-authbyte releases in between add features this service
  does not use, with one visible change: when the authorization server refuses a token request, the
  error no longer repeats the server's answer, so a log line built from that error stops carrying it
  (the message is now `the token call responded <status>`). None of azugo v0.40.0's behaviour
  changes reaches this service: it sets no cookies, issues no redirects after a non-GET request,
  makes no outbound calls through azugo's HTTP client and implements no azugo cache.
- **`go-pdfium` → v1.21.3** (was v1.19.8). It embeds a different PDFium build (the WebAssembly
  binary changed), so previews are rendered by a newer PDFium. The rendering tests and the four fuzz
  targets (sniffing, PDF inspection, image pages, text pagination) pass on it; check a few previews
  of your own documents after upgrading.

### Notes

- The image build now caches Go modules and compiled packages between builds. The binary is built by
  the same command with the same flags; only the build's layer order and caches changed.
- CI's linter moved to golangci-lint v2.14.0. The earlier release cannot read Go 1.27.2's compiled
  standard library and stops before linting anything.
- The gate is green on Go 1.27.2: `go mod verify`, `go mod tidy -diff`, build, vet, `gofmt`,
  golangci-lint v2.14.0, `go test -race` with **0 races**, and the four fuzz targets for 30 seconds
  each with no failing input; `govulncheck` reports **no vulnerabilities found**.

## v0.1.1

### Fixed — a version tag points at the signed image digest again

Publishing a release re-pointed the version tag by rewrapping the image manifest into a new
manifest list, which gave the tag a **different digest from the one the signature covers** — so
verifying the signature on a version tag failed. The retag is now a plain pull, tag and push, which
keeps the digest and therefore keeps the signature valid. Separately, a release published right
after a merge could race the branch build; the job now waits for the image to be published before
tagging.

**A version tag published before this needs one release re-publish** to be re-pointed at the signed
digest. Verifying the rolling `:develop` or `:latest` tag was never affected.

### Changed — the metrics endpoint no longer offers OpenMetrics

A scraper that asked for the OpenMetrics format by sending `Accept: application/openmetrics-text`
used to be answered in it, with the `# EOF` terminator that format requires. This service now
answers in the Prometheus text format whatever the scraper asks for, and writes no `# EOF`:

```http
GET /metrics
Accept: application/openmetrics-text

200 OK
Content-Type: text/plain; version=0.0.4; charset=utf-8
```

**The metric names, labels and values are unchanged**, so Prometheus — and anything else that
accepts the plain-text exposition format — needs nothing done. Two setups need a look: a scrape
configuration that *requires* the OpenMetrics content type, and a check that reads a missing
`# EOF` as a truncated scrape. Both need their expectation relaxed.

The endpoint itself is unchanged otherwise: still `/metrics` (or `METRICS_PATH`), still enabled by
default, and still answered only for trusted addresses (`METRICS_TRUSTED_IPS`, `127.0.0.1` by
default) — so if nothing scrapes this service, there is nothing to do. The change arrives from the
web framework this service is built on rather than from a change of its own, carried in with the
shared libraries below.

### Notes

- The shared libraries moved to their current releases — the auth client at v0.21.0 and the
  platform kit at v1.11.2 — which carried the web framework, the HTTP stack and the JOSE library up
  with them. No endpoint, field, error or setting of this service changed, and no configuration
  needs touching. The move also clears two published advisories in the cryptography library this
  service depends on; a third has no fix available yet and was already present before the move, and
  the vulnerability scanner reports nothing this service's own code can reach.

### Changed — the shared libraries move to their current releases

`go-platform-kit` v1.11.3, `go-authbyte` v0.23.1 and `go-sec-events` v1.2.1, plus the image
library `golang.org/x/image` to v0.46.0. No endpoint, field, error or setting changes with them,
nothing in your configuration needs touching, and rendering behaviour is unchanged. Two crossed
releases are worth naming: `go-authbyte` v0.23.0 added a way to tell a natural person's identity
code from an organisation's, and `go-sec-events` v1.2.0 allows a security event to be emitted from
work with no request behind it. Both are additions to the libraries.

## v0.1.0 — 2026-09-01

Initial code.

The previewbyte document preview service as first released: untrusted document bytes rendered
into inert raster pages with an optional text layer, behind a WASM-sandboxed parser. Renders
PDF, common images (PNG/JPEG/GIF), plain text and Markdown, and — when an external converter
is configured — Office documents (.docx/.xlsx/.pptx). Holds no durable data and no signing
keys. MIT.
