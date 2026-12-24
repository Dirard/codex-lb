package upstream

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/coder/websocket"
)

const (
	websocketMessageLimitHeader = "X-Codex-Websocket-Max-Message-Bytes"
	// announcedMessageBytes is what ChatGPT announced in December 2026. It
	// counts until the first handshake of this process.
	announcedMessageBytes = 128 << 20
	// SafeWebSocketMessageBytes passes on every known server: older ones
	// announced nothing and refused more than 16 MiB. Leave 2 MiB for the envelope.
	SafeWebSocketMessageBytes = 14 << 20

	// Codex sends frames of this size, too. Pongs pass between frames.
	websocketFrameBytes = 1 << 20
	// websocketUploadTimeout bounds a message of several frames; each frame is
	// bounded by HTTPAdapter.websocketWriteTimeout.
	websocketUploadTimeout = 5 * time.Minute
	// largeUploadPause is how long Codex itself stays on HTTP after a refusal.
	largeUploadPause = 5 * time.Minute
)

// messageLimit is what one provider accepts in a WebSocket message.
type messageLimit struct {
	announced   int       // 0 before the first handshake
	pausedUntil time.Time // Large uploads failed recently.
}

func (l messageLimit) bytes(now time.Time) int {
	limit := l.announced
	if limit == 0 {
		limit = announcedMessageBytes
	}
	if now.Before(l.pausedUntil) {
		limit = min(limit, SafeWebSocketMessageBytes)
	}
	return limit
}

// WebSocketMessageLimit is the largest message that is worth sending to the
// provider over a WebSocket now.
func (a *HTTPAdapter) WebSocketMessageLimit(providerID string) int {
	a.sessions.mu.Lock()
	defer a.sessions.mu.Unlock()
	return a.sessions.limits[providerID].bytes(time.Now())
}

// SetLogger receives connection events; call it before the adapter serves requests.
func (a *HTTPAdapter) SetLogger(logger *slog.Logger) { a.sessions.logger = logger }

func (p *websocketSessions) log() *slog.Logger {
	if p.logger == nil {
		return slog.New(slog.DiscardHandler)
	}
	return p.logger
}

func announcedLimit(header http.Header) int {
	limit, err := strconv.Atoi(header.Get(websocketMessageLimitHeader))
	if err != nil || limit <= 0 {
		return SafeWebSocketMessageBytes
	}
	return limit
}

// announceLocked keeps the limit of the latest handshake; p.mu is held.
func (p *websocketSessions) announceLocked(providerID string, limit int) (changed bool) {
	if p.limits == nil {
		p.limits = make(map[string]messageLimit)
	}
	current := p.limits[providerID]
	changed = current.announced != limit
	current.announced = limit
	p.limits[providerID] = current
	return changed
}

// limitFor is the limit for the next message on this connection.
func (p *websocketSessions) limitFor(session *websocketSession) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	limit := p.limits[session.key.ProviderID]
	limit.announced = session.messageBytes
	return limit.bytes(time.Now())
}

func (p *websocketSessions) pauseLargeUploads(providerID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.limits == nil {
		p.limits = make(map[string]messageLimit)
	}
	current := p.limits[providerID]
	current.pausedUntil = time.Now().Add(largeUploadPause)
	p.limits[providerID] = current
}

// handshakeFailure finds the error of a provider that opened no WebSocket for
// a reason that says nothing about the account or the request.
func handshakeFailure(err error) *Error {
	failure := new(Error)
	if errors.As(err, &failure) && !failure.RejectedBeforeExecution && (failure.Code == ErrorCodeConnection || failure.Status >= http.StatusInternalServerError) {
		return failure
	}
	return nil
}

// notAccepted proves that the provider did not run a request: its message was
// refused by size, never sent or left incomplete. fallback permits one HTTP
// attempt for it. A continuation lost its response together with the connection.
func notAccepted(message, previousID string, fallback bool) *Error {
	failure := &Error{Code: ErrorCodeConnection, Message: message, RejectedBeforeExecution: true, WebSocketHTTPFallback: fallback}
	if previousID != "" {
		failure.Code, failure.WebSocketHTTPFallback = ErrorCodeContinuationNotFound, false
	}
	return failure
}

// writeMessage sends one text message. partial reports that its final frame was
// not handed over completely, so the peer cannot have acted on the message;
// without partial an error says nothing about what the peer received.
func (a *HTTPAdapter) writeMessage(ctx context.Context, connection *websocket.Conn, message []byte) (partial bool, err error) {
	if len(message) <= websocketFrameBytes {
		ctx, cancel := context.WithTimeout(ctx, a.websocketWriteTimeout)
		defer cancel()
		return false, connection.Write(ctx, websocket.MessageText, message)
	}
	ctx, cancel := context.WithTimeout(ctx, websocketUploadTimeout)
	defer cancel()
	stalled := time.AfterFunc(a.websocketWriteTimeout, cancel)
	defer stalled.Stop()
	writer, err := connection.Writer(ctx, websocket.MessageText)
	if err != nil {
		return true, err
	}
	if err := writeFrames(writer, message, func() { stalled.Reset(a.websocketWriteTimeout) }); err != nil {
		return true, err
	}
	err = writer.Close() // Writes the final frame, or fails before its last byte.
	return err != nil, err
}

func writeFrames(writer io.Writer, message []byte, progress func()) error {
	for len(message) > 0 {
		size := min(len(message), websocketFrameBytes)
		if _, err := writer.Write(message[:size]); err != nil {
			return err
		}
		progress()
		message = message[size:]
	}
	return nil
}
