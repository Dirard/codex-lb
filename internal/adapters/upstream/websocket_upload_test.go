package upstream

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	opContinuation, opText, opClose, opPing, opPong = 0x0, 0x1, 0x8, 0x9, 0xA
)

// frameSocket is a provider's side of a WebSocket that sees single frames.
type frameSocket struct {
	conn net.Conn
	in   *bufio.Reader
}

// frameServer announces one size per connection; the last one repeats.
func frameServer(t *testing.T, serve func(connection int, socket *frameSocket), announce ...string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var handshakes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		number := int(handshakes.Add(1))
		conn, buffered, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		sum := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
		answer := "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " + base64.StdEncoding.EncodeToString(sum[:]) + "\r\n"
		if size := announce[min(number, len(announce))-1]; size != "" {
			answer += "x-codex-websocket-max-message-bytes: " + size + "\r\n"
		}
		_, _ = io.WriteString(conn, answer+"\r\n")
		serve(number, &frameSocket{conn: conn, in: buffered.Reader})
	}))
	t.Cleanup(server.Close)
	return server, &handshakes
}

func (s *frameSocket) header() (opcode byte, final bool, size int, mask [4]byte, err error) {
	var head [8]byte
	if _, err = io.ReadFull(s.in, head[:2]); err != nil {
		return
	}
	opcode, final, size = head[0]&0xF, head[0]&0x80 != 0, int(head[1]&0x7F)
	switch size {
	case 126:
		_, err = io.ReadFull(s.in, head[:2])
		size = int(binary.BigEndian.Uint16(head[:2]))
	case 127:
		_, err = io.ReadFull(s.in, head[:8])
		size = int(binary.BigEndian.Uint64(head[:8]))
	}
	if err == nil {
		_, err = io.ReadFull(s.in, mask[:])
	}
	return
}

func (s *frameSocket) read() (opcode byte, final bool, payload []byte, err error) {
	opcode, final, size, mask, err := s.header()
	if err != nil {
		return opcode, final, nil, err
	}
	payload = make([]byte, size)
	_, err = io.ReadFull(s.in, payload)
	for i := range payload {
		payload[i] ^= mask[i&3]
	}
	return opcode, final, payload, err
}

// message reads one text message and reports its frame sizes.
func (s *frameSocket) message() (body []byte, frames []int, err error) {
	for {
		opcode, final, payload, err := s.read()
		if err != nil || opcode == opClose {
			return body, frames, errors.Join(err, io.EOF)
		}
		if opcode != opText && opcode != opContinuation {
			continue
		}
		body, frames = append(body, payload...), append(frames, len(payload))
		if final {
			return body, frames, nil
		}
	}
}

func (s *frameSocket) write(opcode byte, payload []byte) {
	head := []byte{0x80 | opcode, byte(len(payload))}
	if len(payload) > 125 {
		head = binary.BigEndian.AppendUint16([]byte{0x80 | opcode, 126}, uint16(len(payload)))
	}
	_, _ = s.conn.Write(append(head, payload...))
}

func (s *frameSocket) close(code uint16) {
	s.write(opClose, binary.BigEndian.AppendUint16(nil, code))
}

func uploadBody(size int, previous string) json.RawMessage {
	body := map[string]any{"model": "m", "input": strings.Repeat("h", size), "stream": true}
	if previous != "" {
		body["previous_response_id"] = previous
	}
	return mustJSON(body)
}

func uploadTarget(server *httptest.Server) Target {
	target := websocketTestTarget(server.URL, "large")
	target.AllowHTTPFallback = true
	return target
}

func drop(Event) error { return nil }

func TestLargeMessageIsSentInBoundedFrames(t *testing.T) {
	const size = 12<<20 + 5 // More than the socket buffers hold.
	server, _ := frameServer(t, func(_ int, socket *frameSocket) {
		if tcp, ok := socket.conn.(*net.TCPConn); ok {
			_ = tcp.SetReadBuffer(64 << 10)
		}
		_, _, first, err := socket.read()
		if err != nil {
			t.Error(err)
			return
		}
		socket.write(opPing, []byte("alive"))
		total, frames, ponged := len(first), []int{len(first)}, false
		for final := false; !final; {
			opcode, last, payload, err := socket.read()
			if err != nil {
				t.Error(err)
				return
			}
			if opcode == opPong {
				ponged = ponged || string(payload) == "alive"
				continue
			}
			total, final, frames = total+len(payload), last, append(frames, len(payload))
			if !final && !ponged {
				time.Sleep(50 * time.Millisecond) // A slow reader keeps the upload going.
			}
		}
		if !ponged {
			t.Error("the ping was answered only after the upload")
		}
		for _, frame := range frames {
			if frame > 1<<20 {
				t.Errorf("a frame has %d bytes", frame)
			}
		}
		if total < size {
			t.Errorf("message has %d bytes in %v", total, frames)
		}
		socket.write(opText, completedFrame("resp_1"))
		body, small, err := socket.message()
		if err != nil || len(small) != 1 || !bytes.Contains(body, []byte(`"previous_response_id":"resp_1"`)) {
			t.Errorf("delta: %.200s frames=%v err=%v", body, small, err)
		}
		socket.write(opText, completedFrame("resp_2"))
	}, "134217728")
	adapter := New(server.Client(), nil)
	defer adapter.Close()
	for i, body := range []json.RawMessage{uploadBody(size, ""), uploadBody(10, "resp_1")} {
		result, err := adapter.OpenStream(t.Context(), uploadTarget(server), Request{Body: body}, drop)
		if err != nil || result.ResponseID != "resp_"+strconv.Itoa(i+1) {
			t.Fatalf("turn %d: %+v %v", i+1, result, err)
		}
	}
}

func TestUnansweredLargeUpload(t *testing.T) {
	const large = SafeWebSocketMessageBytes + 100
	complete := func(end func(*frameSocket)) func(int, *frameSocket) {
		return func(_ int, socket *frameSocket) {
			if _, _, err := socket.message(); err != nil {
				t.Error(err)
			}
			end(socket)
		}
	}
	for _, test := range []struct {
		name                   string
		size                   int
		previous               string
		cancel                 bool
		serve                  func(int, *frameSocket)
		rejected, http, paused bool
		lost                   bool // the response that the message continues is gone
	}{
		{name: "closed in the middle", size: large, rejected: true, http: true, paused: true, serve: func(_ int, socket *frameSocket) { _, _, _, _ = socket.read() }},
		{name: "refused by the first header", size: large, rejected: true, http: true, paused: true, serve: func(_ int, socket *frameSocket) {
			_, _, _, _, _ = socket.header()
			socket.close(1009)
		}},
		{name: "not read", size: large, rejected: true, http: true, paused: true, serve: func(_ int, socket *frameSocket) {
			_, _, _, _ = socket.read()
			time.Sleep(time.Second)
		}},
		{name: "refused in the last data frame", size: large + 900<<10, rejected: true, http: true, paused: true, serve: func(_ int, socket *frameSocket) {
			_ = socket.conn.(*net.TCPConn).SetReadBuffer(64 << 10)
			for {
				_, _, size, _, err := socket.header()
				if err != nil {
					t.Error(err)
					return
				}
				if size < websocketFrameBytes {
					socket.close(1009)
					_, _ = io.Copy(io.Discard, socket.in)
					return
				}
				_, _ = socket.in.Discard(size)
			}
		}},
		{name: "refused by size", size: large, rejected: true, http: true, paused: true, serve: complete(func(socket *frameSocket) { socket.close(1009) })},
		{name: "lost after the whole message", size: large, paused: true, serve: complete(func(*frameSocket) {})},
		{name: "closed after the whole message", size: large, paused: true, serve: complete(func(socket *frameSocket) { socket.close(1011) })},
		{name: "large continuation", size: large, previous: "resp_1", lost: true, rejected: true, paused: true, serve: func(_ int, socket *frameSocket) { _, _, _, _ = socket.read() }},
		{name: "large continuation refused by size", size: large, previous: "resp_1", lost: true, rejected: true, paused: true, serve: complete(func(socket *frameSocket) { socket.close(1009) })},
		{name: "medium continuation", size: 13 << 20, previous: "resp_1", lost: true, rejected: true, serve: func(_ int, socket *frameSocket) { _, _, _, _ = socket.read() }},
		{name: "medium message", size: 13 << 20, rejected: true, serve: func(_ int, socket *frameSocket) { _, _, _, _ = socket.read() }},
		{name: "medium message refused by size", size: 3 << 20, serve: complete(func(socket *frameSocket) { socket.close(1009) })},
		{name: "cancelled by the client", size: large, cancel: true, rejected: true, serve: func(int, *frameSocket) { time.Sleep(time.Second) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			server, handshakes := frameServer(t, func(number int, socket *frameSocket) {
				if test.cancel {
					_, _, _, _ = socket.read()
					cancel()
				}
				if test.previous != "" {
					if _, _, err := socket.message(); err != nil {
						t.Error(err)
					}
					socket.write(opText, completedFrame(test.previous))
				}
				test.serve(number, socket)
			}, "134217728")
			var log bytes.Buffer
			adapter := New(server.Client(), nil)
			defer adapter.Close()
			adapter.SetLogger(slog.New(slog.NewTextHandler(&log, nil)))
			adapter.websocketWriteTimeout, adapter.websocketReuseProbeAfter = 300*time.Millisecond, time.Hour
			target := uploadTarget(server)
			if test.previous != "" {
				if _, err := adapter.OpenStream(ctx, target, Request{Body: uploadBody(10, "")}, drop); err != nil {
					t.Fatal(err)
				}
			}
			result, err := adapter.OpenStream(ctx, target, Request{Body: uploadBody(test.size, test.previous)}, drop)
			if err == nil || result.ResponseID != "" || handshakes.Load() != 1 {
				t.Fatalf("%+v %v handshakes=%d", result, err, handshakes.Load())
			}
			failure := &Error{} // An unclassified failure proves nothing.
			errors.As(err, &failure)
			if failure.RejectedBeforeExecution != test.rejected || failure.WebSocketHTTPFallback != test.http {
				t.Fatalf("rejected=%v fallback=%v: %v", failure.RejectedBeforeExecution, failure.WebSocketHTTPFallback, err)
			}
			if (failure.Code == ErrorCodeContinuationNotFound) != test.lost {
				t.Fatalf("code %q", failure.Code)
			}
			want := 134217728
			if test.paused {
				want = SafeWebSocketMessageBytes
			}
			if got := adapter.WebSocketMessageLimit(target.ProviderID); got != want {
				t.Fatalf("limit after the failure is %d, want %d", got, want)
			}
			if strings.Contains(log.String(), "was not answered") != test.paused || strings.Contains(log.String(), target.AccountID) || strings.Contains(log.String(), target.KeyID) {
				t.Fatalf("log: %s", log.String())
			}
		})
	}
}

func TestMessageAboveTheAnnouncedSizeIsNotUploaded(t *testing.T) {
	for _, test := range []struct {
		name, announce string
		size, limit    int
		paused         bool
	}{
		{"announced", "2097152", 3 << 20, 2 << 20, false},
		{"nothing announced", "", SafeWebSocketMessageBytes, SafeWebSocketMessageBytes, false},
		{"unreadable", "many", SafeWebSocketMessageBytes, SafeWebSocketMessageBytes, false},
		{"after a failure", "134217728", SafeWebSocketMessageBytes, SafeWebSocketMessageBytes, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var messages atomic.Int32
			server, handshakes := frameServer(t, func(_ int, socket *frameSocket) {
				for {
					if _, _, err := socket.message(); err != nil {
						return
					}
					socket.write(opText, completedFrame("resp_"+strconv.Itoa(int(messages.Add(1)))))
				}
			}, test.announce)
			adapter := New(server.Client(), nil)
			defer adapter.Close()
			target := uploadTarget(server)
			if got := adapter.WebSocketMessageLimit(target.ProviderID); got != 128<<20 {
				t.Fatalf("limit before the first handshake is %d", got)
			}
			if test.paused {
				adapter.sessions.pauseLargeUploads(target.ProviderID)
			}
			_, err := adapter.OpenStream(t.Context(), target, Request{Body: uploadBody(test.size, "")}, drop)
			var failure *Error
			if !errors.As(err, &failure) || !failure.WebSocketHTTPFallback || !failure.RejectedBeforeExecution || messages.Load() != 0 {
				t.Fatalf("messages=%d err=%v", messages.Load(), err)
			}
			if got := adapter.WebSocketMessageLimit(target.ProviderID); got != test.limit {
				t.Fatalf("limit is %d, want %d", got, test.limit)
			}
			if result, err := adapter.OpenStream(t.Context(), target, Request{Body: uploadBody(10, "")}, drop); err != nil || result.ResponseID != "resp_1" || handshakes.Load() != 1 {
				t.Fatalf("the connection was not kept: %+v %v handshakes=%d", result, err, handshakes.Load())
			}
			// Without another transport the provider decides.
			target.AllowHTTPFallback = false
			if result, err := adapter.OpenStream(t.Context(), target, Request{Body: uploadBody(test.size, "")}, drop); err != nil || result.ResponseID != "resp_2" {
				t.Fatalf("explicit WebSocket: %+v %v", result, err)
			}
		})
	}
}

// The library waits five seconds for a chance to answer a ping. After that the
// connection has no reader, and the provider must not get the complete message.
func TestPingDuringAStalledUploadLeavesTheMessageIncomplete(t *testing.T) {
	t.Parallel()
	received := make(chan error, 1)
	server, _ := frameServer(t, func(_ int, socket *frameSocket) {
		_ = socket.conn.(*net.TCPConn).SetReadBuffer(64 << 10)
		_, _, _, _ = socket.read()
		time.Sleep(500 * time.Millisecond) // The buffers fill up and a frame blocks.
		socket.write(opPing, []byte("alive"))
		time.Sleep(7 * time.Second)
		_, _, err := socket.message()
		received <- err
	}, "134217728")
	adapter := New(server.Client(), nil)
	defer adapter.Close()
	_, err := adapter.OpenStream(t.Context(), uploadTarget(server), Request{Body: uploadBody(20<<20, "")}, drop)
	var failure *Error
	if !errors.As(err, &failure) || !failure.RejectedBeforeExecution || !failure.WebSocketHTTPFallback {
		t.Fatalf("stalled upload: %v", err)
	}
	if err := <-received; err == nil {
		t.Fatal("the provider received a complete message that the client counts as failed")
	}
}

func TestLargeMessageWithoutAHandshake(t *testing.T) {
	for _, test := range []struct {
		name            string
		status          int // 0 drops the connection
		size            int
		rejected, pause bool
	}{
		{"unavailable", 503, SafeWebSocketMessageBytes, true, true},
		{"dropped", 0, SafeWebSocketMessageBytes, true, true},
		{"rate limit", 429, SafeWebSocketMessageBytes, false, false},
		{"small message", 503, 10, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if test.status == 0 {
					panic(http.ErrAbortHandler)
				}
				w.WriteHeader(test.status)
			}))
			defer server.Close()
			adapter := New(server.Client(), nil)
			defer adapter.Close()
			target := uploadTarget(server)
			_, err := adapter.OpenStream(t.Context(), target, Request{Body: uploadBody(test.size, "")}, drop)
			failure := &Error{}
			if !errors.As(err, &failure) || failure.WebSocketHTTPFallback != test.rejected || failure.RejectedBeforeExecution != test.rejected {
				t.Fatalf("rejected=%v fallback=%v: %v", failure.RejectedBeforeExecution, failure.WebSocketHTTPFallback, err)
			}
			if paused := adapter.WebSocketMessageLimit(target.ProviderID) == SafeWebSocketMessageBytes; paused != test.pause {
				t.Fatalf("paused=%v", paused)
			}
		})
	}
}

func TestLargeHistoryLeavesAConnectionThatTakesLess(t *testing.T) {
	var connections []int
	server, handshakes := frameServer(t, func(number int, socket *frameSocket) {
		for {
			body, _, err := socket.message()
			if err != nil {
				return
			}
			if len(body) > SafeWebSocketMessageBytes {
				connections = append(connections, number)
			}
			socket.write(opText, completedFrame("resp_"+strconv.Itoa(number)))
		}
	}, "", "134217728")
	adapter := New(server.Client(), nil)
	defer adapter.Close()
	old, other := uploadTarget(server), uploadTarget(server)
	other.SessionID = "other"
	for _, target := range []Target{old, other} {
		if _, err := adapter.OpenStream(t.Context(), target, Request{Body: uploadBody(10, "")}, drop); err != nil {
			t.Fatal(err)
		}
	}
	history := Request{Body: uploadBody(SafeWebSocketMessageBytes, "")}
	_, err := adapter.OpenStream(t.Context(), old, history, drop)
	var failure *Error
	if !errors.As(err, &failure) || !failure.WebSocketHTTPFallback {
		t.Fatalf("history on the old connection: %v", err)
	}
	if result, err := adapter.OpenStream(t.Context(), old, history, drop); err != nil || result.ResponseID != "resp_3" || handshakes.Load() != 3 {
		t.Fatalf("next history: %+v %v handshakes=%d", result, err, handshakes.Load())
	}
	if len(connections) != 1 || connections[0] != 3 {
		t.Fatalf("histories arrived on connections %v", connections)
	}
}

func TestLostConversationConnectionIsLogged(t *testing.T) {
	for _, test := range []struct {
		name string
		wait time.Duration
		turn int // the connection ends during a continuation of this size
		drop bool
	}{
		{name: "idle", wait: 50 * time.Millisecond},
		{name: "together with the answer"},
		{name: "during the next turn", turn: 10},
		{name: "during an upload", turn: 8 << 20},
		{name: "dropped during an upload", turn: 8 << 20, drop: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			for range 10 {
				server, _ := frameServer(t, func(_ int, socket *frameSocket) {
					if _, _, err := socket.message(); err != nil {
						return
					}
					socket.write(opText, completedFrame("resp_1"))
					if test.turn != 0 {
						_, _, _, _ = socket.read()
					}
					if test.drop {
						return
					}
					time.Sleep(test.wait)
					socket.close(1001)
					_, _, _, _ = socket.read()
				}, "134217728")
				log := make(chan string, 8)
				adapter := New(server.Client(), nil)
				defer adapter.Close()
				adapter.SetLogger(slog.New(slog.NewTextHandler(lineWriter(log), nil)))
				target := uploadTarget(server)
				if _, err := adapter.OpenStream(t.Context(), target, Request{Body: uploadBody(10, "")}, drop); err != nil {
					t.Fatal(err)
				}
				if test.turn != 0 {
					if _, err := adapter.OpenStream(t.Context(), target, Request{Body: uploadBody(test.turn, "resp_1")}, drop); err == nil {
						t.Fatal("a closed connection answered")
					}
				}
				code := "close_code=1001"
				if test.drop {
					code = "close_code=-1"
				}
				for _, want := range []string{"announced", code} {
					select {
					case line := <-log:
						if !strings.Contains(line, want) || strings.Contains(line, "resp_1") || strings.Contains(line, target.AccountID) || strings.Contains(line, target.KeyID) || strings.Contains(line, target.SessionID) {
							t.Fatalf("log line %q, want %q without identities", line, want)
						}
					case <-time.After(10 * time.Second):
						t.Fatalf("no log line with %q", want)
					}
				}
				_, err := adapter.OpenStream(t.Context(), target, Request{Body: uploadBody(10, "resp_1")}, drop)
				var failure *Error
				if !errors.As(err, &failure) || failure.Code != ErrorCodeContinuationNotFound || !failure.RejectedBeforeExecution {
					t.Fatalf("continuation of the lost connection: %v", err)
				}
				if len(log) != 0 {
					t.Fatalf("logged twice: %s", <-log)
				}
			}
		})
	}
}

func TestOwnCloseIsNotLoggedAsALoss(t *testing.T) {
	for _, name := range []string{"cancelled", "stalled"} {
		t.Run(name, func(t *testing.T) {
			for range 10 {
				ctx, cancel := context.WithCancel(t.Context())
				server, _ := frameServer(t, func(_ int, socket *frameSocket) {
					_, _, _ = socket.message()
					socket.write(opText, completedFrame("resp_1"))
					_, _, _, _ = socket.read()
					if name == "cancelled" {
						cancel()
					}
					time.Sleep(300 * time.Millisecond)
				}, "134217728")
				var log bytes.Buffer
				adapter := New(server.Client(), nil)
				adapter.SetLogger(slog.New(slog.NewTextHandler(&log, nil)))
				adapter.websocketWriteTimeout = 100 * time.Millisecond
				if _, err := adapter.OpenStream(t.Context(), uploadTarget(server), Request{Body: uploadBody(10, "")}, drop); err != nil {
					t.Fatal(err)
				}
				if _, err := adapter.OpenStream(ctx, uploadTarget(server), Request{Body: uploadBody(12<<20, "resp_1")}, drop); err == nil {
					t.Fatal("an upload that nobody read succeeded")
				}
				cancel()
				adapter.Close() // Ends the reader.
				if strings.Contains(log.String(), "provider closed") {
					t.Fatalf("log: %s", log.String())
				}
			}
		})
	}
}

type lineWriter chan string

func (w lineWriter) Write(line []byte) (int, error) {
	w <- string(line)
	return len(line), nil
}
