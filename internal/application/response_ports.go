package application

import (
	"context"
	"encoding/json"
	"time"

	"codex-lb/internal/domain"
)

type Continuations interface {
	// Lookup must include KeyID; an ID from another key is indistinguishable from
	// a missing response. Expired records are never returned.
	GetContinuation(context.Context, string, string, time.Time) (domain.Continuation, error)
	SaveContinuation(context.Context, domain.Continuation, domain.ContinuationBounds) error
	SaveSessionContinuation(context.Context, domain.Continuation, string, domain.ContinuationBounds) error
	// The reservation identifies the settled quota refusal; a stale same-owner
	// mark is a no-op and must not touch a newer logical-session generation.
	MarkContinuationQuotaRefused(context.Context, string, string, string, string) error
}

// ResponseFinalizer commits an attempt's settlement, account outcome and
// ownership as one durable write before the client sees the terminal.
type ResponseFinalizer interface {
	FinalizeResponse(context.Context, domain.ResponseFinalization) (domain.ResponseFinalizationResult, error)
}

type ResponseTarget struct {
	Account               domain.Account
	KeyID                 string
	UseWebSocket          bool
	SSEToWebSocket        bool
	AllowHTTPFallback     bool
	RequiredCapability    bool
	ResponsesLite         bool
	CompatibilityMetadata map[string]string
	SessionID             string
	TurnState             string
	OnFirstUpstreamEvent  func()
	OnInterruptReady      func(chan<- string)
}

type ResponseEvent struct {
	Type string
	Data json.RawMessage
}

// ResponsePrelude holds oversized startup events until an attempt is safe to expose.
// Implementations must bound storage and remove request-owned data on Close.
type ResponsePrelude interface {
	Append(ResponseEvent) error
	Replay(func(ResponseEvent) error) error
	Close() error
}

const MaxResponsePreludeEvents = 8
const MaxResponsePreludeEventBytes = 16 << 20 // Same event boundary as the upstream transports.

type ResponseResult struct {
	ResponseID        string
	Response          json.RawMessage
	Usage             domain.UsageAmount
	UsageKnown        bool
	UsageReported     bool
	AllowMissingUsage bool
	ServiceTier       string
	// TopP is the value that ChatGPT reports for the answer, nil when it is unknown.
	TopP                 *float64
	Failed               bool
	ErrorCode            string
	OutputObserved       bool
	ReasoningTokensKnown bool
	ConnectLatencyMS     int64
	FirstEventMS         int64
	TimingsKnown         bool
	DoneMarker           bool
	// OverHTTP: ChatGPT answered over stateless HTTP, perhaps after a WebSocket attempt.
	OverHTTP bool
}

type ResponseProvider interface {
	Respond(context.Context, ResponseTarget, json.RawMessage, func(ResponseEvent) error) (ResponseResult, error)
}

// ProviderFailure carries classifications established by the upstream adapter.
// QuotaRefused is only true for an explicit provider quota error, never merely
// HTTP 429, a transport timeout or a local admission error.
type ProviderFailure struct {
	Code                    string
	Status                  int
	QuotaRefused            bool
	Dispatched              bool
	WebSocketHTTPFallback   bool
	RejectedBeforeExecution bool
	// AudioRefused is only true for the provider's explicit refusal of audio
	// input by this account.
	AudioRefused bool
	// LimitHeaders are upstream reset headers for an image-limit refusal; the
	// HTTP adapter passes them to the client.
	LimitHeaders map[string][]string
}

func (e *ProviderFailure) Error() string { return e.Code }
