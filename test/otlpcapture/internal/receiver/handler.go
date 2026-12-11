// Package receiver serves the OTLP/HTTP endpoints that Claude Code exports
// telemetry to. It authenticates and decodes each request, then hands it to
// a Sink. It never stores anything itself.
package receiver

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"
)

// DefaultMaxBodyBytes is the body size limit used when Config leaves it unset.
const DefaultMaxBodyBytes = 4 << 20 // 4 MiB

// retryAfterSeconds is sent with 503 responses. OTLP exporters wait at least
// this long before retrying.
const retryAfterSeconds = "30"

// Request is one decoded export request.
type Request struct {
	// Signal is "metrics" or "logs".
	Signal string
	// Format is the wire format's file extension: "pb" or "json".
	Format string
	// Raw is the body as received, after decompression.
	Raw []byte
	// Message is the decoded export request: an
	// *ExportMetricsServiceRequest or an *ExportLogsServiceRequest.
	Message proto.Message
	// ReceivedAt is when the request arrived.
	ReceivedAt time.Time
}

// Sink receives every valid request. If Accept returns an error, the client
// is told to retry later, so Accept must only succeed once the request is
// safely stored.
type Sink interface {
	Accept(ctx context.Context, req Request) error
}

// Config holds the receiver settings. The zero value is usable.
type Config struct {
	// Token, when set, must arrive as "Authorization: Bearer <Token>".
	// Empty disables authentication; only acceptable on loopback.
	Token string
	// MaxBodyBytes caps the request body, both as sent and after
	// decompression. Zero means DefaultMaxBodyBytes.
	MaxBodyBytes int64
	// Logger receives one line per request. Nil means slog.Default().
	Logger *slog.Logger
	// Now returns the current time. Nil means time.Now.
	Now func() time.Time
}

// NewHandler returns an http.Handler serving POST /v1/metrics and
// POST /v1/logs. Other paths get 404 and other methods get 405.
func NewHandler(sink Sink, cfg Config) http.Handler {
	if cfg.MaxBodyBytes <= 0 {
		cfg.MaxBodyBytes = DefaultMaxBodyBytes
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	var tokenHash [sha256.Size]byte
	if cfg.Token != "" {
		tokenHash = sha256.Sum256([]byte(cfg.Token))
	}

	mux := http.NewServeMux()
	for _, s := range signals {
		mux.Handle("POST "+s.path, &signalHandler{signal: s, sink: sink, cfg: cfg, tokenHash: tokenHash})
	}
	return mux
}

// signalHandler handles export requests for one signal.
type signalHandler struct {
	signal    signal
	sink      Sink
	cfg       Config
	tokenHash [sha256.Size]byte
}

func (h *signalHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	log := h.cfg.Logger.With("signal", h.signal.name)

	if !h.authorized(r) {
		log.Warn("rejected request", "status", http.StatusUnauthorized, "remote", r.RemoteAddr)
		http.Error(w, http.StatusText(http.StatusUnauthorized), http.StatusUnauthorized)
		return
	}

	req, err := h.decode(w, r)
	if err != nil {
		status := statusFor(err)
		log.Warn("rejected request", "status", status, "err", err)
		http.Error(w, http.StatusText(status), status)
		return
	}

	if err := h.sink.Accept(r.Context(), req); err != nil {
		// Not stored, so ask the exporter to retry. Never acknowledge
		// data that is not safely on disk.
		log.Error("store request", "err", err)
		w.Header().Set("Retry-After", retryAfterSeconds)
		http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
		return
	}

	f := formatFromExtension(req.Format)
	resp, err := f.marshal(h.signal.newResponse())
	if err != nil {
		// The data is stored; a retry would only be deduplicated.
		log.Error("encode response", "err", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", f.contentType())
	if _, err := w.Write(resp); err != nil {
		log.Warn("write response", "err", err)
	}
	log.Info("accepted request", "bytes", len(req.Raw), "names", h.signal.itemNames(req.Message))
}

// authorized reports whether r carries the configured bearer token. Hashing
// both sides first makes the comparison constant-time regardless of length.
func (h *signalHandler) authorized(r *http.Request) bool {
	if h.cfg.Token == "" {
		return true
	}
	given, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return false
	}
	givenHash := sha256.Sum256([]byte(given))
	return subtle.ConstantTimeCompare(givenHash[:], h.tokenHash[:]) == 1
}

// decode reads and validates one request.
func (h *signalHandler) decode(w http.ResponseWriter, r *http.Request) (Request, error) {
	f, err := parseFormat(r.Header.Get("Content-Type"))
	if err != nil {
		return Request{}, &requestError{status: http.StatusUnsupportedMediaType, err: err}
	}

	raw, err := readBody(w, r, h.cfg.MaxBodyBytes)
	if err != nil {
		return Request{}, err
	}

	msg := h.signal.newRequest()
	if err := f.unmarshal(raw, msg); err != nil {
		return Request{}, &requestError{status: http.StatusBadRequest, err: fmt.Errorf("decode %s request: %w", h.signal.name, err)}
	}
	return Request{
		Signal:     h.signal.name,
		Format:     f.extension(),
		Raw:        raw,
		Message:    msg,
		ReceivedAt: h.cfg.Now().UTC(),
	}, nil
}

// readBody returns the request body, decompressing gzip if needed. It
// enforces limit on both the compressed and the decompressed size, so a
// small gzip bomb cannot exhaust memory.
func readBody(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, error) {
	var body io.Reader = http.MaxBytesReader(w, r.Body, limit)

	switch enc := r.Header.Get("Content-Encoding"); enc {
	case "", "identity":
	case "gzip":
		zr, err := gzip.NewReader(body)
		if err != nil {
			return nil, bodyError(err)
		}
		defer zr.Close()
		body = zr
	default:
		return nil, &requestError{status: http.StatusUnsupportedMediaType, err: fmt.Errorf("unsupported content encoding %q", enc)}
	}

	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, bodyError(err)
	}
	if int64(len(data)) > limit {
		return nil, &requestError{status: http.StatusRequestEntityTooLarge, err: fmt.Errorf("decompressed body exceeds %d bytes", limit)}
	}
	return data, nil
}

// bodyError classifies an error from reading the request body.
func bodyError(err error) error {
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return &requestError{status: http.StatusRequestEntityTooLarge, err: err}
	}
	return &requestError{status: http.StatusBadRequest, err: fmt.Errorf("read body: %w", err)}
}

// requestError is a client error that maps to a specific HTTP status.
type requestError struct {
	status int
	err    error
}

func (e *requestError) Error() string { return e.err.Error() }
func (e *requestError) Unwrap() error { return e.err }

// statusFor returns the HTTP status to report for err: the status of a
// requestError, otherwise 500.
func statusFor(err error) int {
	if reqErr, ok := errors.AsType[*requestError](err); ok {
		return reqErr.status
	}
	return http.StatusInternalServerError
}
