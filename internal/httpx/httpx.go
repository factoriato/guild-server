// Package httpx has the HTTP plumbing shared by every service: JSON
// responses, the error envelope, and a server with graceful shutdown.
package httpx

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

// Error is the error envelope from TECH_SPEC §9.
type Error struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

// WriteJSON writes v with the given status.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// WriteError writes {"error": {...}}.
func WriteError(w http.ResponseWriter, status int, code, message string) {
	WriteJSON(w, status, map[string]Error{"error": {Code: code, Message: message}})
}

// Serve runs srv until SIGINT/SIGTERM, then shuts it down gracefully.
// Extra background work can watch ctx, which is cancelled on shutdown.
func Serve(ctx context.Context, log *slog.Logger, srv *http.Server) error {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	errc := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", srv.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errc <- err
		}
		close(errc)
	}()

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	log.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}

// NewServer returns an http.Server with safe timeouts.
func NewServer(addr string, h http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
}

// Logger returns the JSON logger every service uses.
func Logger(service string) *slog.Logger {
	return slog.New(slog.NewJSONHandler(os.Stdout, nil)).With("service", service)
}

// HealthcheckMain implements "<binary> healthcheck" for container health
// checks in images without a shell or curl. It exits the process when
// os.Args[1] is "healthcheck" and returns otherwise.
func HealthcheckMain(url string) {
	if len(os.Args) < 2 || os.Args[1] != "healthcheck" {
		return
	}
	c := &http.Client{Timeout: 3 * time.Second}
	res, err := c.Get(url)
	if err != nil {
		os.Exit(1)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		os.Exit(1)
	}
	os.Exit(0)
}

// APIError is returned by handlers and written as the error envelope with
// its status code.
type APIError struct {
	Status  int
	Code    string
	Message string
	Details map[string]any
}

func (e *APIError) Error() string { return e.Code + ": " + e.Message }

// Errf builds an APIError.
func Errf(status int, code, format string, args ...any) *APIError {
	return &APIError{Status: status, Code: code, Message: fmt.Sprintf(format, args...)}
}

// WithDetails returns a copy of e with details.
func (e *APIError) WithDetails(d map[string]any) *APIError {
	c := *e
	c.Details = d
	return &c
}

// Common errors. Cross-scope access returns NotFound, never Forbidden, so
// IDs from other tenants can't be probed (TECH_SPEC §3).
var (
	ErrNotFound     = &APIError{Status: http.StatusNotFound, Code: "not_found", Message: "Not found."}
	ErrUnauthorized = &APIError{Status: http.StatusUnauthorized, Code: "unauthorized", Message: "Sign in first."}
	ErrForbidden    = &APIError{Status: http.StatusForbidden, Code: "forbidden", Message: "Your role doesn't allow this."}
	ErrCSRF         = &APIError{Status: http.StatusForbidden, Code: "csrf_failed", Message: "Missing or wrong CSRF token. Reload the page."}
)

// WriteAPIError writes err as the envelope: APIErrors with their status,
// anything else as a 500 without internals.
func WriteAPIError(w http.ResponseWriter, r *http.Request, err error) {
	var ae *APIError
	if errors.As(err, &ae) {
		WriteJSON(w, ae.Status, map[string]Error{"error": {Code: ae.Code, Message: ae.Message, Details: ae.Details}})
		return
	}
	slog.Default().Error("internal error", "path", r.URL.Path, "error", err.Error())
	WriteError(w, http.StatusInternalServerError, "internal", "Something went wrong on the server.")
}

// WriteRequestError is for malformed requests caught by the generated code.
func WriteRequestError(w http.ResponseWriter, _ *http.Request, err error) {
	WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
}

// BodyLimit caps request bodies at max bytes after decompression and
// transparently decodes Content-Encoding: gzip (Lantern ingestion).
func BodyLimit(max int64, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil {
			body := io.Reader(http.MaxBytesReader(w, r.Body, max))
			if strings.EqualFold(r.Header.Get("Content-Encoding"), "gzip") {
				zr, err := gzip.NewReader(body)
				if err != nil {
					WriteError(w, http.StatusBadRequest, "bad_gzip", "The body isn't valid gzip.")
					return
				}
				defer zr.Close()
				body = io.LimitReader(zr, max+1)
				r.Header.Del("Content-Encoding")
			}
			data, err := io.ReadAll(body)
			if err != nil || int64(len(data)) > max {
				WriteError(w, http.StatusRequestEntityTooLarge, "body_too_large", fmt.Sprintf("Request bodies are limited to %d bytes (after decompression).", max))
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(data))
			r.ContentLength = int64(len(data))
		}
		next.ServeHTTP(w, r)
	})
}
