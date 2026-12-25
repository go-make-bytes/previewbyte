package clients

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/gmb-lib/go-authbyte/authclient"
)

// The calls that answer a document's bytes are streamed, because a buffered call
// holds at most 16 MiB of an answer and a document may be larger. The preview
// service still needs the bytes whole (the renderers take them so), so it reads
// them into memory under the caller's limit.
const (
	// documentReadTimeout bounds a document read, its body included: a streamed
	// call has no time limit but its context's deadline.
	documentReadTimeout = 90 * time.Second

	// refusalReadLimit is how much of a refusal's body is read.
	refusalReadLimit = 64 << 10
)

// ErrTooLarge is returned for a document longer than the caller takes in.
var ErrTooLarge = errors.New("clients: the document is larger than the limit")

// Take reserves n bytes of memory for a document about to be read, and may wait
// for them while ctx lives. What it reserved is the caller's to give back, also
// when the read fails after it.
type Take func(ctx context.Context, n int64) error

// readBytesOnBehalf reads a document's bytes on behalf of the end user, at most
// maxBytes of them. It fails closed without a subject token, and maps a non-2xx
// status onto an *HTTPError. A longer document is ErrTooLarge, and one that does
// not have the length its answer declares is an error. A shortened document is
// never returned.
//
// Before the body is read, take is asked for as many bytes as the answer declares,
// or for maxBytes when it declares none. It waits within this read's deadline,
// with the body still unread, and the body is closed when it gives up.
func readBytesOnBehalf(ctx context.Context, d Doer, service, audience, scope, url string, obo OnBehalf, maxBytes int64, take Take) ([]byte, error) {
	if obo.Token == "" {
		return nil, fmt.Errorf("%s: missing on-behalf-of subject token", service)
	}

	ctx, cancel := context.WithTimeout(ctx, documentReadTimeout)
	defer cancel()

	// The bytes as stored (no content coding), so the declared Content-Length is
	// the length of the body that follows.
	header := http.Header{"Accept-Encoding": {"identity"}}

	resp, err := d.DoServiceOnBehalfStream(ctx, audience, scope, obo.Sub, obo.Token, http.MethodGet, url, header, nil)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", service, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// The status is the service's answer even when its words cannot be read.
		body, _ := authclient.ReadAtMost(resp, refusalReadLimit)

		return nil, &HTTPError{Service: service, StatusCode: resp.StatusCode, Body: string(body)}
	}

	size := maxBytes
	if declared, err := strconv.ParseInt(resp.Header.Get("Content-Length"), 10, 64); err == nil && declared >= 0 {
		if declared > maxBytes {
			_ = resp.Body.Close()

			return nil, ErrTooLarge
		}
		size = declared
	}
	if err := take(ctx, size); err != nil {
		_ = resp.Body.Close()

		return nil, fmt.Errorf("%s: read document: %w", service, err)
	}

	data, err := authclient.ReadAtMost(resp, maxBytes)
	if err != nil {
		var tooLarge *authclient.ResponseTooLargeError
		if errors.As(err, &tooLarge) {
			return nil, ErrTooLarge
		}

		return nil, fmt.Errorf("%s: read document: %w", service, err)
	}
	if v := resp.Header.Get("Content-Length"); v != "" {
		if declared, err := strconv.ParseInt(v, 10, 64); err != nil || declared != int64(len(data)) {
			return nil, fmt.Errorf("%s: read document: %d bytes read, %q declared", service, len(data), v)
		}
	}

	return data, nil
}
