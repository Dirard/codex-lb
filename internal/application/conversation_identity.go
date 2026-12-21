package application

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"codex-lb/internal/domain"
)

type conversationIdentity struct {
	SessionID, ThreadID, TurnState string
	SynthesizedTurnState           bool
}

// defaultContinuationBounds keeps the records that bind chats to accounts for
// their whole lifetime; stored histories share a limit of their own.
var defaultContinuationBounds = domain.ContinuationBounds{MaxRecords: 32768, MaxContextBytes: 128 << 20}

type resolvedConversation struct {
	Owner *domain.Continuation
	// Former is the owner of a conversation whose account the key can no longer
	// use. The conversation then has no owner.
	Former            *domain.Continuation
	UpstreamTurnState string
	UnknownTurnState  bool
}

func (options ResponseOptions) identity() conversationIdentity {
	return conversationIdentity{options.SessionID, options.ThreadID, options.TurnState, options.SynthesizedTurnState}
}

func (options CodexOperationOptions) identity() conversationIdentity {
	return conversationIdentity{options.SessionID, options.ThreadID, options.TurnState, options.SynthesizedTurnState}
}

func (identity conversationIdentity) upstreamSessionID(keyID, accountID string) string {
	if identity.SessionID == "" && identity.ThreadID == "" {
		return ""
	}
	session := identity.SessionID
	if identity.ThreadID != "" {
		session = logicalSessionLookupID(identity.SessionID, identity.ThreadID)
	}
	return secretTag([]byte(keyID + "\x00" + accountID + "\x00" + session))
}

func (options CodexOperationOptions) upstreamSessionID(accountID string) string {
	if options.ThreadID == "" {
		return options.SessionID // Preserve the legacy ancillary bare-session wire contract.
	}
	return options.identity().upstreamSessionID(options.KeyID, accountID)
}

func logicalSessionLookupID(session, thread string) string {
	if thread == "" {
		if session == "" {
			return ""
		}
		return sessionLookupID(session)
	}
	framed, _ := json.Marshal([]string{session, thread})
	return fmt.Sprintf("session:thread:%x", sha256.Sum256(framed))
}

func turnStateLookupID(state string) string {
	return fmt.Sprintf("session:turn:%x", sha256.Sum256([]byte(state)))
}

type conversationOwners interface {
	Continuations
	ScopedAccountForOwner(context.Context, string, string, time.Time) (domain.Account, error)
}

// resolveConversation compares independent hard aliases before locality/routing.
// File ownership is checked by the caller once its operation's file pins resolve.
func resolveConversation(ctx context.Context, store conversationOwners, keyID, previous string, identity conversationIdentity, now time.Time) (resolvedConversation, error) {
	result := resolvedConversation{}
	if len(identity.SessionID) > 4096 || len(identity.ThreadID) > 4096 || len(identity.TurnState) > 8192 {
		return result, &ProxyError{Code: "invalid_request", Status: 400, Message: "Conversation identity is too large"}
	}
	if !identity.SynthesizedTurnState {
		result.UpstreamTurnState = identity.TurnState
	}
	type identitySource struct {
		id       string
		previous bool
		turn     bool
	}
	sources := []identitySource{{previous, true, false}, {logicalSessionLookupID(identity.SessionID, identity.ThreadID), false, false}}
	if strings.TrimSpace(identity.TurnState) != "" {
		sources = append(sources, identitySource{turnStateLookupID(identity.TurnState), false, true})
	}
	for _, source := range sources {
		if source.id == "" {
			continue
		}
		owner, err := store.GetContinuation(ctx, keyID, source.id, now)
		if errors.Is(err, domain.ErrNotFound) {
			if source.previous {
				return result, &ProxyError{Code: "previous_response_not_found", Status: 409, Message: "Previous response context is unavailable; resend the full conversation without previous_response_id"}
			}
			if source.turn && !identity.SynthesizedTurnState {
				result.UnknownTurnState = true
			}
			continue
		}
		if err != nil {
			return result, err
		}
		if result.Owner == nil || result.Owner.AccountID != owner.AccountID {
			gone, err := ownerGone(ctx, store, keyID, owner, now)
			if err != nil {
				return result, err
			}
			if gone {
				result.Former = &owner
				if source.previous && owner.FilePinned {
					return result, ownerUnavailable()
				}
				if source.previous {
					return result, resendConversation()
				}
				if source.turn {
					result.UpstreamTurnState = ""
				}
				continue
			}
		}
		if result.Owner != nil && (result.Owner.AccountID != owner.AccountID || result.Owner.AccountGeneration != owner.AccountGeneration || result.Owner.RouteRevision != owner.RouteRevision || result.Owner.ProviderID != owner.ProviderID) {
			if source.turn && identity.SynthesizedTurnState {
				continue // It names a connection of this proxy; the conversation has moved on.
			}
			return result, &ProxyError{Code: "conversation_owner_conflict", Status: 409, Message: "Conversation identity sources have different owners"}
		}
		if result.Owner == nil {
			result.Owner = &owner
		}
		if source.turn && !owner.TurnStateForwardable {
			result.UpstreamTurnState = ""
		}
	}
	if result.Owner != nil {
		result.Former = nil
	} else if result.Former != nil {
		result.UpstreamTurnState, result.UnknownTurnState = "", false // It was a state of that account.
	}
	return result, nil
}

// ownerGone reports whether the key can no longer use the account that a record
// names: it was removed from the key, deactivated or replaced. A record that
// outlives its account must not trap the chat (specs/chat-account-continuity.md
// R8, R9). Quota and load are no reasons.
func ownerGone(ctx context.Context, store conversationOwners, keyID string, owner domain.Continuation, now time.Time) (bool, error) {
	account, err := store.ScopedAccountForOwner(ctx, keyID, owner.AccountID, now)
	if errors.Is(err, domain.ErrNoAccounts) {
		return true, nil
	}
	return err == nil && (!heldBy(owner, account) || account.Provider != owner.ProviderID), err
}

// heldBy reports whether the account is the one that the record names, not a
// later incarnation or route.
func heldBy(owner domain.Continuation, account domain.Account) bool {
	return account.ID == owner.AccountID && account.Generation == owner.AccountGeneration && account.RouteRevision == owner.RouteRevision
}

func (resolved resolvedConversation) validateFileOwner(accountID string, generation, revision int64) error {
	if accountID != "" && resolved.Owner != nil && (resolved.Owner.AccountID != accountID || resolved.Owner.AccountGeneration != generation || resolved.Owner.RouteRevision != revision) {
		return &ProxyError{Code: "file_owner_conflict", Status: 409, Message: "Conversation and input file owners differ"}
	}
	if resolved.UnknownTurnState && resolved.Owner == nil && accountID == "" {
		return &ProxyError{Code: "conversation_owner_required", Status: 409, Message: "Turn-state ownership is unavailable"}
	}
	return nil
}

// conversationAliases are the logical-thread and turn-state aliases of an
// accounted owner; the store fences them by the reservation that settled it.
func conversationAliases(owner domain.Continuation, identity conversationIdentity, forwardTurn bool) []domain.Continuation {
	var aliases []domain.Continuation
	// Aliases resolve the owner's stored context; one copy per response.
	owner.ContextEncrypted, owner.ContextResponseID = nil, owner.ResponseID
	if id := logicalSessionLookupID(identity.SessionID, identity.ThreadID); id != "" {
		alias := owner
		alias.ResponseID = id
		aliases = append(aliases, alias)
	}
	if strings.TrimSpace(identity.TurnState) != "" {
		alias := owner
		alias.ResponseID = turnStateLookupID(identity.TurnState)
		alias.TurnStateForwardable = forwardTurn && !identity.SynthesizedTurnState
		aliases = append(aliases, alias)
	}
	return aliases
}

// rememberConversationAliases publishes only accounted ownership, keeping the
// existing reservation fence across logical-thread and turn-state aliases.
func rememberConversationAliases(ctx context.Context, store Continuations, owner domain.Continuation, identity conversationIdentity, forwardTurn bool, reservationID string, bounds domain.ContinuationBounds) error {
	for _, alias := range conversationAliases(owner, identity, forwardTurn) {
		if err := store.SaveSessionContinuation(ctx, alias, reservationID, bounds); err != nil {
			return err
		}
	}
	return nil
}
