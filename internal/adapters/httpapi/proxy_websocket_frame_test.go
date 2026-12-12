package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"codex-lb/internal/application"
	"github.com/coder/websocket"
)

func frameConnection(t *testing.T, ctx context.Context, server *httptest.Server) *websocket.Conn {
	t.Helper()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/backend-api/codex/responses", &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer synthetic-heartbeat"}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.CloseNow() })
	return conn
}

func largeCreate() []byte {
	return []byte(`{"type":"response.create","model":"gpt-6-sol","input":"` + strings.Repeat("x", 6000) + `"}`)
}

// largeBodies is a request-body budget that holds exactly n largeCreate messages.
func largeBodies(n int) *BodyBudget { return NewBodyBudget(int64(n*len(largeCreate())), 0) }

// heldLarge reports how many whole largeCreate messages the budget holds; -1
// when the charge is not a whole number of messages.
func heldLarge(p *ProxyHandler) int {
	used, size := int(p.bodies.Usage().UsedBytes), len(largeCreate())
	if used%size != 0 {
		return -1
	}
	return used / size
}

func TestLargeWebSocketBodyPermitsDoNotBlockCancellation(t *testing.T) {
	started := make(chan struct{})
	var calls atomic.Int32
	server, _ := heartbeatFixture(t, func(ctx context.Context, target application.ResponseTarget, body json.RawMessage, emit func(application.ResponseEvent) error) (application.ResponseResult, error) {
		if calls.Add(1) == 1 {
			close(started)
			<-ctx.Done()
			return application.ResponseResult{}, ctx.Err()
		}
		return (localReplyProvider{}).Respond(ctx, target, body, emit)
	})
	p := server.Config.Handler.(*ProxyHandler)
	p.bodies = largeBodies(1)
	p.websocketKeepaliveInterval = time.Hour
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn := frameConnection(t, ctx, server)
	if err := conn.Write(ctx, websocket.MessageText, largeCreate()); err != nil {
		t.Fatal(err)
	}
	if err := heartbeatWait(ctx, started); err != nil {
		t.Fatal(err)
	}
	if heldLarge(p) != 1 {
		t.Fatal("active large body was not charged")
	}
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.cancel"}`)); err != nil {
		t.Fatal(err)
	}
	if kind, _ := heartbeatRead(t, ctx, conn); kind != "error" {
		t.Fatal("cancellation did not finish the turn", kind)
	}
	if heldLarge(p) != 0 {
		t.Fatal("cancelled body retained a charge")
	}
	for _, invalid := range []string{
		`{` + strings.Repeat(" ", 6000),
		`{"type":"unsupported","padding":"` + strings.Repeat("x", 6000) + `"}`,
		`{"type":"response.create","model":123,"input":"` + strings.Repeat("x", 6000) + `"}`,
	} {
		if err := conn.Write(ctx, websocket.MessageText, []byte(invalid)); err != nil {
			t.Fatal(err)
		}
		if kind, _ := heartbeatRead(t, ctx, conn); kind != "error" {
			t.Fatal(kind)
		}
		if heldLarge(p) != 0 {
			t.Fatal("invalid frame retained a body charge")
		}
	}
	if err := conn.Write(ctx, websocket.MessageText, largeCreate()); err != nil {
		t.Fatal(err)
	}
	if kind, _ := heartbeatRead(t, ctx, conn); kind != "response.completed" {
		t.Fatal(kind)
	}
	// Terminal delivery is acknowledged before the handler releases the input.
	for deadline := time.Now().Add(time.Second); heldLarge(p) != 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("completed body retained a charge")
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("invalid or cancelled work replayed: %d", calls.Load())
	}
}

func TestLargeQueuedWebSocketBodiesReleaseOnOverflowAndDisconnect(t *testing.T) {
	for _, overflow := range []bool{false, true} {
		t.Run(map[bool]string{false: "disconnect", true: "overflow"}[overflow], func(t *testing.T) {
			started := make(chan struct{})
			var calls atomic.Int32
			server, _ := heartbeatFixture(t, func(ctx context.Context, _ application.ResponseTarget, _ json.RawMessage, _ func(application.ResponseEvent) error) (application.ResponseResult, error) {
				if calls.Add(1) == 1 {
					close(started)
				}
				<-ctx.Done()
				return application.ResponseResult{}, ctx.Err()
			})
			p := server.Config.Handler.(*ProxyHandler)
			p.bodies = largeBodies(2)
			p.websocketKeepaliveInterval = time.Hour
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			conn := frameConnection(t, ctx, server)
			if err := conn.Write(ctx, websocket.MessageText, largeCreate()); err != nil {
				t.Fatal(err)
			}
			if err := heartbeatWait(ctx, started); err != nil {
				t.Fatal(err)
			}
			if err := conn.Write(ctx, websocket.MessageText, largeCreate()); err != nil {
				t.Fatal(err)
			}
			for deadline := time.Now().Add(time.Second); heldLarge(p) != 2; time.Sleep(time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("queued body not charged")
				}
			}
			if overflow {
				if err := conn.Write(ctx, websocket.MessageText, largeCreate()); err != nil {
					t.Fatal(err)
				}
				_, body, err := conn.Read(ctx)
				if err != nil || !strings.Contains(string(body), "local_capacity_exceeded") {
					t.Fatalf("body pressure was not reported: %s %v", body, err)
				}
			}
			conn.CloseNow()
			for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(time.Millisecond) {
				sockets := len(p.websockets)
				if sockets == 0 && p.bodies.Usage().UsedBytes == 0 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("cleanup leaked socket=%d bodies=%d", sockets, heldLarge(p))
				}
			}
			if calls.Load() != 1 {
				t.Fatal("queued/unread generation was dispatched")
			}
		})
	}
}

func TestLargeWebSocketCurrentAndStagedRequestsComplete(t *testing.T) {
	started, finish := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	server, _ := heartbeatFixture(t, func(ctx context.Context, target application.ResponseTarget, body json.RawMessage, emit func(application.ResponseEvent) error) (application.ResponseResult, error) {
		if calls.Add(1) == 1 {
			close(started)
			if err := heartbeatWait(ctx, finish); err != nil {
				return application.ResponseResult{}, err
			}
		}
		return (localReplyProvider{}).Respond(ctx, target, body, emit)
	})
	p := server.Config.Handler.(*ProxyHandler)
	p.bodies = largeBodies(2)
	p.websocketKeepaliveInterval = time.Hour
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn := frameConnection(t, ctx, server)
	for range 2 {
		if err := conn.Write(ctx, websocket.MessageText, largeCreate()); err != nil {
			t.Fatal(err)
		}
		if err := heartbeatWait(ctx, started); err != nil {
			t.Fatal(err)
		}
	}
	for deadline := time.Now().Add(time.Second); heldLarge(p) != 2; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("next message was not staged beside its current response")
		}
	}
	close(finish)
	for range 2 {
		if kind, _ := heartbeatRead(t, ctx, conn); kind != "response.completed" {
			t.Fatal("staged response did not complete", kind)
		}
	}
	if calls.Load() != 2 {
		t.Fatal("staged response was dropped or replayed")
	}
}

func TestLargeWebSocketCreateAbove32MiBUsesAvailableBudget(t *testing.T) {
	const size = (32 << 20) + 1
	const prefix = `{"type":"response.create","model":"gpt-6-sol","input":"`
	frame := bytes.Repeat([]byte{'x'}, size)
	copy(frame, prefix)
	copy(frame[size-2:], `"}`)
	bodies := NewBodyBudget(size, 0)
	server, _ := heartbeatFixtureInterval(t, func(ctx context.Context, target application.ResponseTarget, body json.RawMessage, emit func(application.ResponseEvent) error) (application.ResponseResult, error) {
		if !bytes.Contains(body, frame[len(prefix)-1:size-1]) {
			t.Errorf("incomplete WebSocket input, received %d bytes", len(body))
		}
		if used := bodies.Usage().UsedBytes; used != size {
			t.Errorf("dispatched frame charge = %d, want %d", used, size)
		}
		return (localReplyProvider{}).Respond(ctx, target, body, emit)
	}, time.Hour)
	server.Config.Handler.(*ProxyHandler).bodies = bodies
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn := frameConnection(t, ctx, server)

	other := bodies.lease("other-request")
	held := other.grow(size-8192, true)
	if err := conn.Write(ctx, websocket.MessageText, frame); err != nil {
		t.Fatal(err)
	}
	if _, body, err := conn.Read(ctx); err != nil || !bytes.Contains(body, []byte("local_capacity_exceeded")) {
		t.Fatalf("overflow not reported: %s %v", body, err)
	}
	if usage := bodies.Usage(); usage.UsedBytes != held || usage.Rejected != 1 {
		t.Fatalf("rejection changed another request's charge: %+v", usage)
	}
	other.release()
	if err := conn.Write(ctx, websocket.MessageText, frame); err != nil {
		t.Fatal(err)
	}
	if kind, _ := heartbeatRead(t, ctx, conn); kind != "response.completed" {
		t.Fatalf("same frame with sufficient budget: %s", kind)
	}
	for deadline := time.Now().Add(time.Second); bodies.Usage().UsedBytes != 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("completed frame retained its charge")
		}
	}
}

func TestLargePartialWebSocketFrameDisconnectReleasesPermit(t *testing.T) {
	var calls atomic.Int32
	server, store := heartbeatFixture(t, func(context.Context, application.ResponseTarget, json.RawMessage, func(application.ResponseEvent) error) (application.ResponseResult, error) {
		calls.Add(1)
		return application.ResponseResult{}, nil
	})
	p := server.Config.Handler.(*ProxyHandler)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn := frameConnection(t, ctx, server)
	writer, err := conn.Writer(ctx, websocket.MessageText)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte(strings.Repeat("x", 16<<10))); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(time.Second); p.bodies.Usage().UsedBytes == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("partial large input was not charged")
		}
	}
	conn.CloseNow()
	for deadline := time.Now().Add(time.Second); ; time.Sleep(time.Millisecond) {
		if len(p.websockets) == 0 && p.bodies.Usage().UsedBytes == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("partial input leaked its charges")
		}
	}
	key, err := store.GetAPIKey(ctx, "heartbeat-key")
	if err != nil || key.Limits[0].CurrentValue != 0 || calls.Load() != 0 {
		t.Fatal("partial input created billable work")
	}
}

func TestWebSocketInputPressurePreservesSameActiveTurn(t *testing.T) {
	started := make(chan struct{})
	stopped := make(chan struct{})
	var calls atomic.Int32
	server, _ := heartbeatFixture(t, func(ctx context.Context, _ application.ResponseTarget, _ json.RawMessage, _ func(application.ResponseEvent) error) (application.ResponseResult, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		<-ctx.Done()
		close(stopped)
		return application.ResponseResult{}, ctx.Err()
	})
	p := server.Config.Handler.(*ProxyHandler)
	p.bodies = largeBodies(1)
	p.websocketKeepaliveInterval = time.Hour
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	active := frameConnection(t, ctx, server)
	if err := active.Write(ctx, websocket.MessageText, largeCreate()); err != nil {
		t.Fatal(err)
	}
	if err := heartbeatWait(ctx, started); err != nil {
		t.Fatal(err)
	}
	if err := active.Write(ctx, websocket.MessageText, largeCreate()); err != nil {
		t.Fatal(err)
	}
	_, body, err := active.Read(ctx)
	if err != nil || !strings.Contains(string(body), "local_capacity_exceeded") {
		t.Fatalf("overflow: %s %v", body, err)
	}
	select {
	case <-stopped:
		t.Fatal("excess input cancelled the admitted turn")
	default:
	}
	if heldLarge(p) != 1 || calls.Load() != 1 {
		t.Fatal("excess input changed admission or dispatched upstream")
	}
	if err := active.Write(ctx, websocket.MessageText, []byte(`{"type":"response.cancel"}`)); err != nil {
		t.Fatal(err)
	}
	if kind, _ := heartbeatRead(t, ctx, active); kind != "error" {
		t.Fatal(kind)
	}
	if heldLarge(p) != 0 {
		t.Fatal("cancelled body retained a charge")
	}
}
