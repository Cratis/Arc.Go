// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc

import (
	"bufio"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/cratis/arc.go/internal/logging"
)

type responseWriter struct {
	http.ResponseWriter
	status       int
	hijacked     bool
	beforeCommit func()
}

func (w *responseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *responseWriter) WriteHeader(status int) {
	if isInterimStatus(status) {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	if w.status == 0 {
		if w.beforeCommit != nil {
			w.beforeCommit()
		}
		w.status = status
		w.ResponseWriter.WriteHeader(status)
	}
}
func isInterimStatus(status int) bool {
	if status < 100 || status >= 200 {
		return false
	}
	return status != http.StatusSwitchingProtocols
}

func (w *responseWriter) commitImplicitHeaders() {
	if w.beforeCommit == nil {
		return
	}
	if w.status == 0 && !w.hijacked {
		w.beforeCommit()
	}
}

func (w *responseWriter) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(200)
	}
	return w.ResponseWriter.Write(body)
}

type flushCapability interface {
	http.Flusher
	FlushError() error
}

type flushWriter struct{ w *responseWriter }

func (w flushWriter) Flush() {
	// The legacy Flusher interface cannot return an error. ResponseController
	// uses FlushError instead, preserving streaming delivery acknowledgements.
	_ = w.FlushError()
}
func (w flushWriter) FlushError() error {
	if w.w.status == 0 {
		w.w.WriteHeader(200)
	}
	return http.NewResponseController(w.w.ResponseWriter).Flush()
}

type hijackWriter struct{ w *responseWriter }

func (w hijackWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, buffer, err := w.w.ResponseWriter.(http.Hijacker).Hijack()
	if err == nil {
		w.w.hijacked = true
	}
	return conn, buffer, err
}

type pushWriter struct{ w *responseWriter }

func (w pushWriter) Push(target string, options *http.PushOptions) error {
	return w.w.ResponseWriter.(http.Pusher).Push(target, options)
}

type writerCapabilities uint8

const (
	canFlush writerCapabilities = 1 << iota
	canHijack
	canPush
)

func detectWriterCapabilities(w http.ResponseWriter) writerCapabilities {
	var capabilities writerCapabilities
	if _, flush := w.(http.Flusher); flush {
		capabilities |= canFlush
	}
	if _, hijack := w.(http.Hijacker); hijack {
		capabilities |= canHijack
	}
	if _, push := w.(http.Pusher); push {
		capabilities |= canPush
	}
	return capabilities
}

func observingWriter(base *responseWriter) http.ResponseWriter {
	capabilities := detectWriterCapabilities(base.ResponseWriter)
	f := flushWriter{base}
	h := hijackWriter{base}
	p := pushWriter{base}
	switch capabilities {
	case canFlush | canHijack | canPush:
		return struct {
			*responseWriter
			flushCapability
			http.Hijacker
			http.Pusher
		}{base, f, h, p}
	case canFlush | canHijack:
		return struct {
			*responseWriter
			flushCapability
			http.Hijacker
		}{base, f, h}
	case canFlush | canPush:
		return struct {
			*responseWriter
			flushCapability
			http.Pusher
		}{base, f, p}
	case canHijack | canPush:
		return struct {
			*responseWriter
			http.Hijacker
			http.Pusher
		}{base, h, p}
	case canFlush:
		return struct {
			*responseWriter
			flushCapability
		}{base, f}
	case canHijack:
		return struct {
			*responseWriter
			http.Hijacker
		}{base, h}
	case canPush:
		return struct {
			*responseWriter
			http.Pusher
		}{base, p}
	default:
		return base
	}
}
func (a *Application) serveObserved(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	base := &responseWriter{ResponseWriter: w}
	if l := a.localization; l != nil {
		tag := l.selectLanguage(r, a.options.HTTP.MaxQueryBytes, a.localizationHandshake(r))
		r = r.WithContext(WithUILanguage(r.Context(), tag))
		// Apply at commit to include downstream Vary tokens and keep
		// even reader-controlled and raw responses private in cookie mode.
		base.beforeCommit = func() { l.applyHeaders(w, tag) }
	}
	a.serveIngress(observingWriter(base), r, base)
	base.commitImplicitHeaders()
	if a.options.Logger == nil {
		return
	}
	status := base.status
	if status == 0 {
		status = 200
	}
	route := a.observedRoute(r)
	// String applies the full escaping rules; keep explicit CR/LF replacements
	// visible to CodeQL at the sink and mark the value to avoid escaping it twice.
	escapedRoute := logging.Escaped(strings.ReplaceAll(strings.ReplaceAll(logging.String(route), "\r", `\r`), "\n", `\n`))
	a.options.Logger.DebugContext(r.Context(), "Arc HTTP request completed", "method", r.Method, "route", escapedRoute, "status", status, "duration", time.Since(started), "correlationId", w.Header().Get(a.options.HTTP.CorrelationHeader))
}

func (a *Application) observedRoute(r *http.Request) string {
	if _, exists := a.routeTable[r.URL.Path]; exists {
		return r.URL.Path
	}
	if _, pattern := a.rawMux.Handler(r); pattern != "" {
		return pattern
	}
	return "unmatched"
}
