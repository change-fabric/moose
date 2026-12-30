// Package store is moose-email's persistence layer: accounts, OAuth state,
// approvals, the send ledger, per-account contacts and audit metadata.
//
// All business rules live here, once, on top of the small Backend interface in
// backend.go. The dynamo and sqlite packages implement Backend only, and the
// storetest suite runs against both, so every conditional write (code redeem,
// refresh rotation, send claim, cap reservation) behaves the same on each.
//
// Secrets are never stored in the clear: codes, sessions and refresh tokens are
// keyed by the hex sha256 of the value (HashSecret), and an account's Google
// refresh token is held as an envelope-sealed blob.
package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/change-fabric/moose/internal/accounts/palette"
	"github.com/change-fabric/moose/internal/email/provider"
)

// Errors the Store returns. Callers compare with errors.Is.
var (
	ErrNotFound          = errors.New("emailstore: not found")
	ErrConflict          = errors.New("emailstore: conflict")
	ErrBatchTooLarge     = errors.New("emailstore: contact batch too large")
	ErrBatchApplied      = errors.New("emailstore: contact batch already applied")
	ErrInvalidColor      = errors.New("emailstore: color must be #rrggbb")
	ErrInvalidPattern    = errors.New("emailstore: pattern is not one of the palette patterns")
	ErrNicknameTaken     = errors.New("emailstore: nickname already used by another account")
	ErrExpired           = errors.New("emailstore: expired")
	ErrAlreadyRedeemed   = errors.New("emailstore: already redeemed")
	ErrAlreadyClaimed    = errors.New("emailstore: send already claimed")
	ErrLeaseHeld         = errors.New("emailstore: another worker holds a live lease on this send")
	ErrRateLimited       = errors.New("emailstore: hourly cap reached")
	ErrInvalidSignature  = errors.New("emailstore: signature must be at most 1000 characters of plain text")
	ErrInvalidNickname   = errors.New("emailstore: nickname must be 1 to 24 characters with no control characters")
	ErrInvalidTransition = errors.New("emailstore: state does not allow this transition")
)

// Retention windows. Dynamo deletes lazily (up to 48h after the ttl), so
// readers still check the explicit Expires fields.
const (
	AuditTTL           = 90 * 24 * time.Hour
	ApprovalTTL        = 24 * time.Hour
	LedgerTTL          = 90 * 24 * time.Hour
	AuthCodeRetention  = 10 * time.Minute // kept past expiry so a second redeem is detected
	CapRetention       = 2 * time.Hour    // after the end of the counted hour
	ConnectStateTTL    = 15 * time.Minute
	RefreshIdleTTL     = 30 * 24 * time.Hour
	RefreshAbsoluteTTL = 90 * 24 * time.Hour
	RefreshGrace       = 10 * time.Second
	DefaultHourlyCap   = 10
)

// Account statuses (R1).
const (
	StatusOK           = "ok"
	StatusNeedsReauth  = "needs_reauth"
	StatusError        = "error"
	StatusDisconnected = "disconnected"
	// StatusProviderDisabled is never stored. GateProviders reports it for an
	// account whose provider is switched off in config (email.microsoft.enabled
	// false), so tools hide the account while its credentials stay untouched.
	StatusProviderDisabled = "provider_disabled"
)

// Canonical provider names. Records written before Phase 4 say "gmail"; the
// store reads that as ProviderGoogle (see Account.upgrade) and rewrites the
// record the next time it is patched.
const (
	ProviderGoogle    = "google"
	ProviderMicrosoft = "microsoft"
	// ProviderSMTPIMAP is the general SMTP submission and IMAP provider. Its
	// secret is a sealed JSON blob (smtpimap.Credential), not an OAuth token.
	ProviderSMTPIMAP = "smtpimap"
	// ProviderProton is Proton Mail through Bridge. Its secret is the same
	// sealed smtpimap.Credential; the provider keeps no drafts.
	ProviderProton      = "proton"
	providerLegacyGmail = "gmail"
)

// Services an account can grant. A record with no Services is a legacy
// mail-only account.
const (
	ServiceMail     = "mail"
	ServiceCalendar = "calendar"
)

// ServiceGrant is what one service was actually granted: the scopes the
// provider reported, not the scopes that were asked for.
type ServiceGrant struct {
	Scopes    []string  `json:"scopes,omitempty"`
	GrantedAt time.Time `json:"granted_at"`
	// LastError says why the provider last refused this service while the
	// account itself still worked, such as FailAuth. Empty once a call on the
	// service works; a new grant starts without it.
	LastError string `json:"last_error,omitempty"`
}

// Account is one connected mailbox. IDs are opaque ("acc_<base32>") and never
// the address. IsDefault is derived on read from the owner's default pointer.
type Account struct {
	Owner string `json:"owner"`
	ID    string `json:"id"`
	// Provider names the mailbox provider: ProviderGoogle, ProviderMicrosoft or ProviderSMTPIMAP.
	Provider string `json:"provider"`
	// ProviderUID is the provider's stable identity for the mailbox, used to
	// recognise a reconnect: for Gmail it is the lowercased profile address.
	ProviderUID string `json:"provider_uid"`
	Address     string `json:"address"`
	DisplayName string `json:"display_name,omitempty"`
	// Nickname is the display form; its slug is unique per owner.
	Nickname  string   `json:"nickname"`
	Groups    []string `json:"groups,omitempty"`
	IsDefault bool     `json:"-"`
	// ColorIndex is the legacy palette index, kept for compatibility. Color
	// and Pattern supersede it: Color is canonical lowercase #rrggbb and
	// Pattern one of palette.Patterns. Both are empty on accounts created
	// before they were stored, until cmd/moose-migrate-colors fills them.
	ColorIndex int    `json:"color_index"`
	Color      string `json:"color,omitempty"`
	Pattern    string `json:"pattern,omitempty"`
	// LogoID names the account's current logo, empty when it has none. The
	// picture is in a row of its own (AccountLogo), so listing accounts never
	// reads it. Only SetAccountLogo and DisconnectAccount change it.
	LogoID string `json:"logo_id,omitempty"`
	// Signature is the owner's plain-text sign-off, appended to the body of
	// every message moose builds for this account. Empty means none. Only the
	// owner sets it, on the accounts page; NormalizeSignature bounds it.
	Signature   string     `json:"signature,omitempty"`
	Status      string     `json:"status"`
	LastSyncAt  *time.Time `json:"last_sync_at,omitempty"`
	LastError   string     `json:"last_error,omitempty"`
	SendEnabled bool       `json:"send_enabled"`
	// InviteEnabled is the per-account calendar invite opt-in, off by default.
	InviteEnabled bool                  `json:"invite_enabled,omitempty"`
	HourlyCap     int                   `json:"hourly_cap"`
	Caps          provider.Capabilities `json:"capabilities"`
	// Scopes is every scope the provider reports as granted, across services.
	Scopes []string `json:"scopes,omitempty"`
	// Services records what each service was granted. Absent on legacy records,
	// where the store defaults it to {mail}.
	Services map[string]ServiceGrant `json:"services,omitempty"`
	// RefreshToken is the envelope-sealed provider refresh token. Empty once
	// the account is disconnected. Only SetAccountCredential changes it after
	// creation.
	RefreshToken []byte `json:"refresh_token,omitempty"`
	// Version counts credential writes. SetAccountCredential is conditional on
	// it, so two refreshers that read the same version cannot both write back.
	Version int64     `json:"version,omitempty"`
	Created time.Time `json:"created"`
	Updated time.Time `json:"updated"`
}

// OAuthClient is a dynamically registered MCP client.
type OAuthClient struct {
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	RedirectURIs []string  `json:"redirect_uris"`
	Created      time.Time `json:"created"`
}

// AuthCode is a single-use authorization code, keyed by its hash.
type AuthCode struct {
	Hash          string `json:"hash"`
	Owner         string `json:"owner"`
	ClientID      string `json:"client_id"`
	RedirectURI   string `json:"redirect_uri"`
	CodeChallenge string `json:"code_challenge"`
	Resource      string `json:"resource"`
	// FamilyID names the token family minted on redeem; a replay revokes it.
	FamilyID   string     `json:"family_id"`
	Created    time.Time  `json:"created"`
	Expires    time.Time  `json:"expires"`
	RedeemedAt *time.Time `json:"redeemed_at,omitempty"`
	// TTL is the retention deadline set by the store.
	TTL time.Time `json:"-"`
}

// Session kinds.
const (
	SessionDashboard = "dashboard"
	SessionAccess    = "access"
)

// Session is a dashboard login or an MCP access token, keyed by hash.
type Session struct {
	Hash     string    `json:"hash"`
	Kind     string    `json:"kind"`
	Owner    string    `json:"owner"`
	ClientID string    `json:"client_id,omitempty"`
	FamilyID string    `json:"family_id,omitempty"`
	Audience string    `json:"audience,omitempty"`
	Scope    string    `json:"scope,omitempty"`
	Created  time.Time `json:"created"`
	Expires  time.Time `json:"expires"`
	Revoked  bool      `json:"revoked"`
	TTL      time.Time `json:"-"`
}

// RefreshFamily is one chain of rotating refresh tokens.
type RefreshFamily struct {
	ID          string     `json:"id"`
	Owner       string     `json:"owner"`
	ClientID    string     `json:"client_id"`
	Audience    string     `json:"audience,omitempty"`
	CurrentHash string     `json:"current_hash"`
	PrevHash    string     `json:"prev_hash,omitempty"`
	PrevUntil   *time.Time `json:"prev_until,omitempty"`
	// GraceUsed is set once the previous token has been replayed within the grace window.
	GraceUsed bool `json:"grace_used,omitempty"`
	// GracePair is the sealed token pair the winning rotation handed out. A
	// concurrent loser replaying the previous token inside the grace window
	// gets this pair once, so it ends up holding the family's current token.
	GracePair   []byte    `json:"grace_pair,omitempty"`
	Created     time.Time `json:"created"`
	LastRotated time.Time `json:"last_rotated"`
	IdleExpires time.Time `json:"idle_expires"`
	AbsExpires  time.Time `json:"abs_expires"`
	Revoked     bool      `json:"revoked"`
}

// RotateOutcome says what RotateRefresh did with the presented token.
type RotateOutcome string

const (
	// OutcomeRotated: the presented token was current; the family now holds the new hash.
	OutcomeRotated RotateOutcome = "rotated"
	// OutcomeGraceReplay: the presented token was the previous one, replayed
	// within the grace window for the first time. The caller may hand out the
	// winner's pair once.
	OutcomeGraceReplay RotateOutcome = "grace_replay"
	// OutcomeReused: any other reuse. The whole family is now revoked.
	OutcomeReused RotateOutcome = "reused"
	// OutcomeRevoked and OutcomeExpired: the family cannot rotate.
	OutcomeRevoked RotateOutcome = "revoked"
	OutcomeExpired RotateOutcome = "expired"
)

// AuthTxn is one in-flight /authorize browser transaction, keyed by the hash
// of the secret polling handle the browser holds in its cookie. The dashboard
// sign-in it waits on is bound to the same hash through the request payload.
type AuthTxn struct {
	Hash          string `json:"hash"`
	Owner         string `json:"owner"`
	ClientID      string `json:"client_id"`
	RedirectURI   string `json:"redirect_uri"`
	CodeChallenge string `json:"code_challenge"`
	Resource      string `json:"resource"`
	Scope         string `json:"scope,omitempty"`
	State         string `json:"state,omitempty"`
	// RequestID and PayloadSHA256 identify the approver request the poll
	// verifies a receipt against.
	RequestID     string    `json:"request_id"`
	PayloadSHA256 string    `json:"payload_sha256"`
	Expires       time.Time `json:"expires"`
	TTL           time.Time `json:"-"`
}

// ConnectState is the server side of one connect attempt.
type ConnectState struct {
	Hash     string `json:"hash"`
	Owner    string `json:"owner"`
	Verifier string `json:"verifier"`
	// Provider names the provider the attempt started for (ProviderGoogle or
	// ProviderMicrosoft). A state written before the field existed reads as
	// empty, which means Google.
	Provider string `json:"provider,omitempty"`
	// ReconnectID names the account being reconnected, if any.
	ReconnectID string `json:"reconnect_id,omitempty"`
	// GrantAccountID and Service mark an incremental consent: the attempt adds
	// Service (ServiceCalendar) to that existing account and never creates or
	// reconnects one. The attempt is bound to the account, the provider (above)
	// and the service, and the callback accepts it only when the identity the
	// provider returns is the account's own.
	GrantAccountID string `json:"grant_account_id,omitempty"`
	Service        string `json:"service,omitempty"`
	// Nickname is the requested nickname for a new account, if any.
	Nickname string    `json:"nickname,omitempty"`
	Expires  time.Time `json:"expires"`
	TTL      time.Time `json:"-"`
}

// Approval is moose-email's local record of one approver request.
type Approval struct {
	ID             string `json:"id"`
	Owner          string `json:"owner"`
	Kind           string `json:"kind"`
	AccountID      string `json:"account_id,omitempty"`
	IdempotencyKey string `json:"idempotency_key"`
	PayloadSHA256  string `json:"payload_sha256"`
	Payload        []byte `json:"payload,omitempty"`
	ApprovalURL    string `json:"approval_url,omitempty"`
	DraftID        string `json:"draft_id,omitempty"`
	RFC822SHA256   string `json:"rfc822_sha256,omitempty"`
	// Snapshot is the envelope-sealed approved RFC822 (send requests only).
	Snapshot []byte `json:"snapshot,omitempty"`
	// ThreadID is the provider thread the approved message is sent into.
	ThreadID string    `json:"thread_id,omitempty"`
	Status   string    `json:"status"`
	Created  time.Time `json:"created"`
	Expires  time.Time `json:"expires"`
	TTL      time.Time `json:"-"`
}

// Approval statuses held locally.
const (
	ApprovalPending  = "pending"
	ApprovalApproved = "approved"
	ApprovalConsumed = "consumed"
	ApprovalDenied   = "denied"
	ApprovalExpired  = "expired"
)

// Send ledger states (Phase 14 drives the transitions).
const (
	SendClaimed     = "claimed"
	SendDispatching = "dispatching"
	SendSent        = "sent"
	SendFailed      = "failed"
	SendUnknown     = "unknown"
	SendWouldSend   = "would_send"
	// SendStaging is a native draft-send whose staging draft is being created. It
	// is the mutex of that step: only the call that moved the row from claimed
	// creates the draft. Nothing has been issued in this state.
	SendStaging = "staging"
	// SendSubmitted is a native draft-send the provider accepted (Graph 202) but
	// whose Sent copy has not been seen: the send is asynchronous, so it is not a
	// failure and not yet sent. It resolves by correlating the staging id.
	SendSubmitted = "submitted"
	// SendSentMismatch is terminal: the correlated Sent copy differs from the
	// approved message. Mail may have been delivered; it is never retried.
	SendSentMismatch = "sent_mismatch"
)

// SendRow is the durable ledger entry for one send request.
type SendRow struct {
	RequestID         string `json:"request_id"`
	Owner             string `json:"owner"`
	AccountID         string `json:"account_id"`
	State             string `json:"state"`
	ProviderMessageID string `json:"provider_message_id,omitempty"`
	// StagingID is the id of the staging draft a native draft-send (Graph) sends,
	// and StagingMessageID its RFC822 Message-ID. Both are written before the send
	// is issued. SentID is the id of the correlated Sent copy once seen.
	StagingID        string `json:"staging_id,omitempty"`
	StagingMessageID string `json:"staging_message_id,omitempty"`
	SentID           string `json:"sent_id,omitempty"`
	// SendIssuedAt is when the send intent was persisted, immediately before the
	// send call. A row with it set may have been sent, whatever it says next.
	SendIssuedAt time.Time `json:"send_issued_at,omitempty"`
	// ReconcileAttempts counts looks for the Sent copy; LastReconcile is the
	// latest.
	ReconcileAttempts int       `json:"reconcile_attempts,omitempty"`
	LastReconcile     time.Time `json:"last_reconcile,omitempty"`
	// Seq counts the row's state changes. Each transition that moves a request
	// towards an outcome writes an outbox row with this number (P1-5), and the
	// approver ignores a report older than the one it holds.
	Seq int64 `json:"seq,omitempty"`
	// SweepDone is set once the sweeper has nothing more to do for the row, which
	// takes it out of the sweep index.
	SweepDone bool `json:"sweep_done,omitempty"`
	// LeaseOwner and LeaseExpires are the executor's lease on a claimed row:
	// whoever holds an unexpired lease is the only worker that may continue the
	// send, and nobody steals a live one. A lease past its expiry belongs to a
	// worker that died, and the next worker takes it (LeaseSend).
	LeaseOwner   string    `json:"lease_owner,omitempty"`
	LeaseExpires time.Time `json:"lease_expires,omitempty"`
	// DispatchStarted is the durable dispatch_started marker: it is written in
	// the same conditional write that moves the row to dispatching, immediately
	// before the provider call. A row with it may have been sent, whatever
	// happened next, so recovery never retries it.
	DispatchStarted time.Time `json:"dispatch_started,omitempty"`
	// TrustResults says what enrollment did with each approved trust change
	// once the send went out. Empty means none were recorded yet.
	TrustResults []TrustResult `json:"trust_results,omitempty"`
	// PostSendPending is set in the same write that moves the row to sent and
	// cleared by MarkPostSendDone once enrollment and its audit succeeded. It
	// is the durable record of owed post-send work, so a crash or a failed
	// step is retried by a status read or the sweeper. Rows sent before the
	// field existed never carry it and are never recovered.
	PostSendPending bool `json:"post_send_pending,omitempty"`
	// SentAt is when the row moved to sent; Updated moves on later writes.
	SentAt time.Time `json:"sent_at,omitempty"`
	// Hour is the cap bucket the claim was counted in (HourKey).
	Hour    string    `json:"hour"`
	Created time.Time `json:"created"`
	Updated time.Time `json:"updated"`
	TTL     time.Time `json:"-"`
}

// Contact trust levels.
const (
	TrustNew     = "new"
	TrustKnown   = "known"
	TrustTrusted = "trusted"
	TrustBlocked = "blocked"
)

// Contact is one address as seen by one account. Contacts never cross accounts.
type Contact struct {
	AccountID string    `json:"account_id"`
	Address   string    `json:"address"`
	Trust     string    `json:"trust"`
	Tags      []string  `json:"tags,omitempty"`
	Updated   time.Time `json:"updated"`
}

// MaxContactBatch is the most addresses one contact-trust-batch may hold. The
// local claim and every contact change share one transaction, and DynamoDB
// allows 100 writes in one.
const MaxContactBatch = 50

// ContactBatchRow is the local ledger entry for one applied contact-trust-batch
// request. Its presence means the request's changes were applied: the row is
// written in the same transaction as the changes.
type ContactBatchRow struct {
	RequestID string `json:"request_id"`
	Owner     string `json:"owner"`
	AccountID string `json:"account_id"`
	// Applied lists the addresses now trusted.
	Applied []string `json:"applied"`
	// Skipped lists approved addresses that were left alone because they are
	// blocked: a block set after the request was made still wins.
	Skipped []string `json:"skipped,omitempty"`
	// Known, on input, lists addresses to record as known if they have no
	// contact yet (the recipients of a send that carried no trust change for
	// them). On output it lists the ones created. A contact that exists is
	// left alone, whatever its trust.
	Known   []string  `json:"known,omitempty"`
	Created time.Time `json:"created"`
	TTL     time.Time `json:"-"`
}

// ContactFilter narrows ListContacts. Empty fields match everything.
type ContactFilter struct {
	Trust string
	Tag   string
}

// AuditEvent is metadata only: never a body, token or approval URL.
type AuditEvent struct {
	At         time.Time `json:"at"`
	Owner      string    `json:"owner"`
	RequestID  string    `json:"request_id"`
	AccountID  string    `json:"account_id,omitempty"`
	Tool       string    `json:"tool"`
	Recipients []string  `json:"recipients,omitempty"`
	BodySHA256 string    `json:"body_sha256,omitempty"`
	ApprovalID string    `json:"approval_id,omitempty"`
	Detail     string    `json:"detail,omitempty"`
	// ExpiresAt is the retention deadline set by the store (At + AuditTTL).
	ExpiresAt time.Time `json:"-"`
}

// Store is the email persistence interface.
type Store interface {
	Accounts
	OAuthClients
	AuthCodes
	Sessions
	WorkspaceSessions
	RefreshFamilies
	ConnectStates
	AuthTxns
	Approvals
	SendLedger
	Outbox
	HourlyCap
	CalendarLedger
	Contacts
	DraftMetas
	Settings
	Audit
	Close() error
}

// Accounts holds connected mailboxes. Keys: PK OWNER#<owner>, SK ACCT#<id>, so
// listing an owner's accounts is one query; a NICK#<slug> row enforces nickname
// uniqueness in the same transaction as the account; an address index serves
// dedupe lookups.
type Accounts interface {
	// CreateAccount writes the account and its nickname row atomically.
	// ErrConflict if the id exists, ErrNicknameTaken if the slug is used.
	CreateAccount(ctx context.Context, a Account) error
	// UpdateAccount applies p to the account: only the fields p sets change, on
	// a fresh read, so a concurrent credential write is never overwritten and
	// the credential is never written here at all. It moves the nickname row on
	// rename. ErrNotFound, ErrNicknameTaken.
	UpdateAccount(ctx context.Context, owner, id string, p AccountPatch) error
	// SetAccountCredential replaces the sealed credential and bumps Version, but
	// only if the stored Version equals expectVersion (ErrConflict otherwise:
	// reload, re-read the credential and retry). Nothing else on the record
	// changes. ErrNotFound if the account is gone. Disconnecting bumps
	// Version too, so a write-back that read the credential before a disconnect
	// cannot revive the account.
	SetAccountCredential(ctx context.Context, owner, id string, cred []byte, expectVersion int64) error
	GetAccount(ctx context.Context, owner, id string) (Account, error)
	// ListAccounts returns every account of owner, oldest first.
	ListAccounts(ctx context.Context, owner string) ([]Account, error)
	// FindAccountByAddress looks an account up by its lowercased address.
	FindAccountByAddress(ctx context.Context, owner, address string) (Account, error)
	// SetDefaultAccount makes id the owner's only default account, atomically.
	SetDefaultAccount(ctx context.Context, owner, id string) error
	// SetAccountLogo stores png as the account's logo under a new LogoID,
	// replacing any earlier one; an empty png removes it. A disconnected
	// account cannot be given one (ErrInvalidTransition).
	SetAccountLogo(ctx context.Context, owner, id string, png []byte) error
	// AccountLogo returns the logo named logoID. Any other logo the account
	// holds now, or none, is ErrNotFound.
	AccountLogo(ctx context.Context, owner, id, logoID string) ([]byte, error)
	// DisconnectAccount deletes the sealed tokens and the logo, turns send off
	// and sets the status to disconnected. The nickname row and id are kept, so a later
	// reconnect keeps the same identity.
	DisconnectAccount(ctx context.Context, owner, id string, now time.Time) error
}

// AccountPatch is a partial update of an account's non-credential fields. A nil
// field is left alone. The sealed credential is deliberately not here.
type AccountPatch struct {
	Nickname      *string
	Groups        *[]string
	ColorIndex    *int
	Color         *string // a valid #rrggbb, stored lowercase; "" clears it
	Pattern       *string // one of palette.Patterns; "" clears it
	HourlyCap     *int
	SendEnabled   *bool
	InviteEnabled *bool
	Signature     *string // checked by NormalizeSignature; "" clears it
	Status        *string
	LastError     *string
	LastSyncAt    *time.Time
	// Profile fields, refreshed when an account reconnects.
	DisplayName *string
	Address     *string
	ProviderUID *string
	Caps        *provider.Capabilities
	Scopes      *[]string
	Services    *map[string]ServiceGrant
	// ServiceError sets or clears one service's LastError and leaves the rest of
	// Services as stored.
	ServiceError *ServiceErrorPatch
}

// ServiceErrorPatch records how a call on one service went. It applies only
// while the service still has the grant the call was made under, named by its
// GrantedAt, which every reconnect and grant of the service renews. So a call
// that began before a reconnect cannot mark the new grant as failing. The
// credential version would be too strict: a call can rotate the refresh token
// itself and still has a result to record.
type ServiceErrorPatch struct {
	Service string
	Reason  string // empty clears it
	Grant   time.Time
}

// Ptr returns a pointer to v, for building an AccountPatch.
func Ptr[T any](v T) *T { return &v }

// upgrade normalises a record written by an older version. It is the one place
// legacy provider ids and a missing Services map are interpreted.
func (a *Account) upgrade() {
	if a.Provider == providerLegacyGmail {
		a.Provider = ProviderGoogle
	}
	if len(a.Services) == 0 {
		a.Services = map[string]ServiceGrant{ServiceMail: {Scopes: append([]string(nil), a.Scopes...), GrantedAt: a.Created}}
	}
}

// OAuthClients holds DCR registrations.
type OAuthClients interface {
	CreateOAuthClient(ctx context.Context, c OAuthClient) error // ErrConflict on duplicate id
	GetOAuthClient(ctx context.Context, id string) (OAuthClient, error)
}

// AuthCodes holds single-use authorization codes.
type AuthCodes interface {
	CreateAuthCode(ctx context.Context, c AuthCode) error
	// RedeemAuthCode marks the code redeemed with a conditional write. The
	// first call returns the code. Any later call returns the code with
	// ErrAlreadyRedeemed, so the caller can revoke the tokens issued from it.
	// An unredeemed code past its expiry returns ErrExpired and cannot be redeemed.
	RedeemAuthCode(ctx context.Context, hash string, now time.Time) (AuthCode, error)
}

// Sessions holds dashboard sessions and access tokens.
type Sessions interface {
	CreateSession(ctx context.Context, s Session) error
	GetSession(ctx context.Context, hash string) (Session, error)
	RevokeSession(ctx context.Context, hash string) error
}

// WorkspaceSessions holds the revocation records of the shared workspace
// session (cookie moose_ws). The cookie itself is signed and stateless; a
// WSREV#sid row is the single source of truth for "signed out". Reads are
// strongly consistent on every backend.
type WorkspaceSessions interface {
	// RevokeWorkspaceSession writes the revocation row for sid. It is idempotent.
	// The row may be deleted once until has passed (the session's absolute expiry).
	RevokeWorkspaceSession(ctx context.Context, sid string, until time.Time) error
	// WorkspaceSessionRevoked reports whether sid has a revocation row. An error
	// means the answer is unknown; callers must treat the session as revoked.
	WorkspaceSessionRevoked(ctx context.Context, sid string) (bool, error)
}

// RefreshFamilies holds rotating refresh token chains.
type RefreshFamilies interface {
	CreateRefreshFamily(ctx context.Context, f RefreshFamily) error
	GetRefreshFamily(ctx context.Context, id string) (RefreshFamily, error)
	// RotateRefresh presents a refresh token hash and, if it is the current one,
	// atomically swaps in newHash. Of two concurrent presentations exactly one
	// rotates; the other sees the previous token (grace replay or reuse).
	RotateRefresh(ctx context.Context, familyID, presentedHash, newHash string, now time.Time) (RotateOutcome, error)
	// RotateRefreshWithPair is RotateRefresh that also records pair (the sealed
	// tokens being handed out) on the family when the rotation wins, in the
	// same write. A grace replay reads it back with GetRefreshFamily.
	RotateRefreshWithPair(ctx context.Context, familyID, presentedHash, newHash string, pair []byte, now time.Time) (RotateOutcome, error)
	// RevokeFamily revokes the family and every session minted in it.
	RevokeFamily(ctx context.Context, familyID string) error
}

// ConnectStates holds in-flight Google connect attempts.
type ConnectStates interface {
	PutConnectState(ctx context.Context, c ConnectState) error
	// TakeConnectState deletes and returns the state; ErrNotFound if absent,
	// already taken, or expired.
	TakeConnectState(ctx context.Context, hash string, now time.Time) (ConnectState, error)
}

// AuthTxns holds in-flight /authorize transactions.
type AuthTxns interface {
	// PutAuthTxn stores a transaction; ErrConflict if the hash exists.
	PutAuthTxn(ctx context.Context, t AuthTxn) error
	// GetAuthTxn reads a transaction without consuming it; ErrNotFound if
	// absent, taken or expired.
	GetAuthTxn(ctx context.Context, hash string, now time.Time) (AuthTxn, error)
	// TakeAuthTxn deletes and returns the transaction with a conditional
	// delete, so of two concurrent callers exactly one wins; the other gets
	// ErrNotFound.
	TakeAuthTxn(ctx context.Context, hash string, now time.Time) (AuthTxn, error)
}

// Approvals holds moose-email's view of approver requests.
type Approvals interface {
	// CreateApproval stores a new request. If the idempotency key already
	// exists it returns the stored request and created=false.
	CreateApproval(ctx context.Context, a Approval, now time.Time) (got Approval, created bool, err error)
	GetApproval(ctx context.Context, id string) (Approval, error)
	// FindApprovalByKey returns the approval created under an idempotency key,
	// or ErrNotFound.
	FindApprovalByKey(ctx context.Context, key string) (Approval, error)
	// TransitionApproval moves the status to `to` if it is currently one of
	// `from` (ErrInvalidTransition otherwise). clearSnapshot drops the sealed
	// RFC822 in the same write.
	TransitionApproval(ctx context.Context, id string, from []string, to string, clearSnapshot bool) (Approval, error)
	// FindApprovals returns the approvals of one kind for one account, newest
	// first. It reads a secondary index, which may lag a moment on DynamoDB.
	FindApprovals(ctx context.Context, kind, accountID string) ([]Approval, error)
	// ListApprovalSweep returns the ids of approvals of the swept kinds
	// (SweptKind) still marked for the sweeper. It reads a secondary index,
	// which may lag a moment on DynamoDB.
	ListApprovalSweep(ctx context.Context) ([]string, error)
	// DropApprovalSweep removes an approval's sweep marker once the approval
	// is settled. A marker already gone is not an error.
	DropApprovalSweep(ctx context.Context, id string) error
}

// SendLedger is the durable double-send guard.
type SendLedger interface {
	// ClaimSend atomically writes a `claimed` row (ErrAlreadyClaimed if the
	// request already has one) and reserves one slot of the account's hourly
	// cap (ErrRateLimited at capLimit). Either failure aborts both writes.
	ClaimSend(ctx context.Context, row SendRow, capLimit int) error
	GetSend(ctx context.Context, requestID string) (SendRow, error)
	// AdvanceSend moves the row from `from` to `to`, conditional on the
	// current state (ErrConflict otherwise).
	AdvanceSend(ctx context.Context, requestID, from, to, providerMessageID string, now time.Time) (SendRow, error)
	// LeaseSend takes the executor lease on a claimed row for owner until now
	// plus ttl, by a conditional write. It succeeds when the row has no lease,
	// the lease has expired, or owner already holds it; a live lease held by
	// another owner is ErrLeaseHeld, and a row that is no longer claimed is
	// ErrConflict. It never changes the state, so it queues no outcome.
	LeaseSend(ctx context.Context, requestID, owner string, ttl time.Duration, now time.Time) (SendRow, error)
	// FailSend moves the row from `from` to `failed` and releases its cap slot
	// in one transaction.
	FailSend(ctx context.Context, requestID, from string, now time.Time) error
	// PatchSend writes the staging, correlation and reconciliation fields of a
	// native draft-send row and moves it from `from` to `to` (they may be equal),
	// conditional on the current state (ErrConflict otherwise). Only the fields
	// set in patch are written. A row that has a StagingID enters the sweep index
	// until a patch sets SweepDone.
	PatchSend(ctx context.Context, requestID, from, to string, patch SendPatch, now time.Time) (SendRow, error)
	// RecordSendTrust stores the enrollment results on a sent row, once, and
	// queues them for the approver in the same transaction under a new
	// sequence: the sent outcome was queued before enrollment ran, and the
	// approver ignores a repeat at the sequence it holds. ErrConflict when the
	// row is not sent or already holds results.
	RecordSendTrust(ctx context.Context, requestID string, results []TrustResult, now time.Time) (SendRow, error)
	// MarkPostSendDone clears PostSendPending once the post-send work of a
	// sent row (enrollment and its audit) has all succeeded. A row already
	// done is left alone.
	MarkPostSendDone(ctx context.Context, requestID string) error
	// ListSendSweep returns the rows the sweeper has work for: those with a
	// staging draft it has not finished with (to reconcile, or whose staging
	// draft may need cleaning) and sent rows whose post-send work is pending.
	// It reads the secondary index, which may lag a moment on DynamoDB.
	ListSendSweep(ctx context.Context) ([]SendRow, error)
}

// SendPatch is a partial update of a SendRow. Zero fields are left alone.
type SendPatch struct {
	StagingID         string
	StagingMessageID  string
	SentID            string
	ProviderMessageID string
	SendIssuedAt      time.Time
	// ReconcileAttempts is written when ReconcileAttempts > 0, with LastReconcile.
	ReconcileAttempts int
	LastReconcile     time.Time
	SweepDone         bool
}

// HourlyCap counts sends per account per UTC hour.
type HourlyCap interface {
	// ReserveCap adds one to the account's counter for the hour containing t,
	// conditional on count < limit (ErrRateLimited otherwise).
	ReserveCap(ctx context.Context, accountID string, t time.Time, limit int) error
	ReleaseCap(ctx context.Context, accountID string, t time.Time) error
	HourlyCount(ctx context.Context, accountID string, t time.Time) (int, error)
}

// Contacts holds per-account contact trust. Keys: PK ACCT#<id>, SK CONTACT#<address>.
type Contacts interface {
	PutContact(ctx context.Context, c Contact) error
	GetContact(ctx context.Context, accountID, address string) (Contact, error) // ErrNotFound means "new"
	ListContacts(ctx context.Context, accountID string, f ContactFilter) ([]Contact, error)
	// ApplyContactBatch promotes addresses to trusted and records row, in one
	// atomic write: either the claim and every change land, or nothing does.
	// Addresses that are blocked are skipped and listed in the row. Tags are
	// kept. row.Known addresses with no contact become known in the same
	// write. Changing nothing, it returns ErrBatchApplied when row.RequestID
	// was already applied (GetContactBatch then holds the answer),
	// ErrBatchTooLarge when the writes do not fit one transaction, and
	// ErrConflict when the contacts kept changing under it (retry later).
	// addresses may be empty when row.Known is not.
	ApplyContactBatch(ctx context.Context, row ContactBatchRow, addresses []string) (ContactBatchRow, error)
	// GetContactBatch returns the ledger row of an applied batch, or ErrNotFound.
	GetContactBatch(ctx context.Context, requestID string) (ContactBatchRow, error)
}

// DraftMeta is what moose remembers about a draft it created: the thread the
// message belongs to and, for a reply, which account received the original.
// Gmail's raw draft carries neither in a form moose can rely on.
type DraftMeta struct {
	AccountID string `json:"account_id"`
	DraftID   string `json:"draft_id"`
	ThreadID  string `json:"thread_id,omitempty"`
	// ReplyAccountID is the account that received the message being replied
	// to. It is empty when the draft is not a reply.
	ReplyAccountID string    `json:"reply_account_id,omitempty"`
	Updated        time.Time `json:"updated"`
}

// DraftMetaTTL is how long a draft's notes are kept.
const DraftMetaTTL = 30 * 24 * time.Hour

// DraftMetas holds notes about drafts, keyed PK ACCT#<id>, SK DRAFT#<draft id>.
type DraftMetas interface {
	PutDraftMeta(ctx context.Context, m DraftMeta) error
	GetDraftMeta(ctx context.Context, accountID, draftID string) (DraftMeta, error) // ErrNotFound if none
}

// KillState is the send kill switch.
type KillState struct {
	On     bool      `json:"on"`
	Reason string    `json:"reason,omitempty"`
	At     time.Time `json:"at"`
}

// Settings holds deployment-wide switches that can change while the server runs.
type Settings interface {
	// SetKillSwitch turns the send kill switch on or off. While it is on, no
	// request dispatches a send; requests and reads are unaffected.
	SetKillSwitch(ctx context.Context, on bool, reason string, now time.Time) error
	// KillSwitch reads the switch. An unset switch is off.
	KillSwitch(ctx context.Context) (KillState, error)
	// SetProviderKillSwitch is the kill switch scoped to one provider
	// (ProviderGoogle, ProviderMicrosoft): while it is on no account of that
	// provider dispatches a send. The global switch still applies on top.
	SetProviderKillSwitch(ctx context.Context, provider string, on bool, reason string, now time.Time) error
	// ProviderKillSwitch reads one provider's switch. An unset switch is off.
	ProviderKillSwitch(ctx context.Context, provider string) (KillState, error)
}

// Audit holds metadata-only audit rows with a 90-day ttl.
type Audit interface {
	AppendAudit(ctx context.Context, e AuditEvent) error
	// AppendAuditOnce appends e only if no event was appended under key
	// before, and returns ErrConflict, writing nothing, if one was. It makes a
	// cleanup step that may run twice (a call and its recovery) audit once.
	AppendAuditOnce(ctx context.Context, e AuditEvent, key string) error
	// ListAudit returns the owner's events at or after since, newest first.
	ListAudit(ctx context.Context, owner string, since time.Time, limit int) ([]AuditEvent, error)
}

// HashSecret returns the hex sha256 used as the storage key for codes, session
// tokens and refresh tokens.
func HashSecret(secret string) string {
	h := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(h[:])
}

// HourKey names the cap bucket for t: the UTC hour as YYYYMMDDHH.
func HourKey(t time.Time) string { return t.UTC().Format("2006010215") }

var idEnc = base32.StdEncoding.WithPadding(base32.NoPadding)

// NewAccountID returns a fresh opaque id, "acc_" plus 16 lowercase base32 chars.
func NewAccountID() string {
	var b [10]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(fmt.Sprintf("emailstore: random: %v", err))
	}
	return "acc_" + strings.ToLower(idEnc.EncodeToString(b[:]))
}

// NormalizeNickname validates a nickname (1 to 24 characters, no control
// characters) and returns its trimmed display form and its slug. The slug is
// lowercase with runs of whitespace collapsed to one dash.
func NormalizeNickname(nick string) (display, slug string, err error) {
	display = strings.TrimSpace(nick)
	if n := utf8.RuneCountInString(display); n < 1 || n > 24 {
		return "", "", ErrInvalidNickname
	}
	for _, r := range display {
		if unicode.IsControl(r) {
			return "", "", ErrInvalidNickname
		}
	}
	slug = strings.Join(strings.Fields(strings.ToLower(display)), "-")
	return display, slug, nil
}

// MaxSignatureRunes caps an account signature.
const MaxSignatureRunes = 1000

// NormalizeSignature validates a signature and returns its stored form: CRLF
// folded to LF, trailing whitespace on each line and blank lines at either end
// dropped. It allows at most MaxSignatureRunes characters and no control
// characters other than newline and tab. An empty result means no signature.
func NormalizeSignature(sig string) (string, error) {
	if !utf8.ValidString(sig) {
		return "", ErrInvalidSignature
	}
	sig = strings.ReplaceAll(sig, "\r\n", "\n")
	lines := strings.Split(sig, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t")
	}
	sig = strings.Trim(strings.Join(lines, "\n"), "\n")
	if utf8.RuneCountInString(sig) > MaxSignatureRunes {
		return "", ErrInvalidSignature
	}
	for _, r := range sig {
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			return "", ErrInvalidSignature
		}
	}
	return sig, nil
}

// MarkNeedsReauth records needs_reauth and reason on the stored account
// unless it is already disconnected. A failure to record it is not fatal: the
// caller still reports the auth failure, and the next call retries.
func MarkNeedsReauth(ctx context.Context, s Store, a Account, reason string) {
	if s == nil {
		return
	}
	cur, err := s.GetAccount(ctx, a.Owner, a.ID)
	if err != nil || cur.Status == StatusDisconnected {
		return
	}
	_ = s.UpdateAccount(ctx, a.Owner, a.ID, AccountPatch{Status: Ptr(StatusNeedsReauth), LastError: Ptr(reason)})
}

// Reasons a call failed that say something about the account itself. They are
// recorded in LastError while the stored status stays ok, so calls keep
// reaching the account and the first one that works clears them.
const (
	FailProviderError = "provider_error"
	FailNoMailbox     = "no_mailbox"
)

// Failing reports whether a is ok but its last call failed with one of the
// Fail reasons. Tools and the accounts page show such an account as an error.
func Failing(a Account) bool {
	return a.Status == StatusOK && (a.LastError == FailProviderError || a.LastError == FailNoMailbox)
}

// MarkFailing records reason on an ok account. Any other status already says
// more and is left alone. A failure to record it is not fatal.
func MarkFailing(ctx context.Context, s Store, a Account, reason string) {
	if s == nil {
		return
	}
	cur, err := s.GetAccount(ctx, a.Owner, a.ID)
	if err != nil || cur.Status != StatusOK || cur.LastError == reason {
		return
	}
	_ = s.UpdateAccount(ctx, a.Owner, a.ID, AccountPatch{LastError: Ptr(reason)})
}

// ClearFailing removes a Fail reason after a call on the account worked. It
// costs a read only when a, as the caller loaded it, was failing.
func ClearFailing(ctx context.Context, s Store, a Account) {
	if s == nil || !Failing(a) {
		return
	}
	cur, err := s.GetAccount(ctx, a.Owner, a.ID)
	if err != nil || !Failing(cur) {
		return
	}
	_ = s.UpdateAccount(ctx, a.Owner, a.ID, AccountPatch{LastError: Ptr("")})
}

// FailAuth is the LastError of a service, or of a whole account, whose provider
// refused its credential.
const FailAuth = "provider_auth_failed"

// ServiceError is the reason service is failing on an account that otherwise
// works, or empty. An account in any other status already says more.
func (a Account) ServiceError(service string) string {
	if a.Status != StatusOK {
		return ""
	}
	return a.Services[service].LastError
}

// ServiceErrors is every failing service's reason, or nil.
func (a Account) ServiceErrors() map[string]string {
	var out map[string]string
	for _, svc := range a.ServiceNames() {
		if reason := a.ServiceError(svc); reason != "" {
			if out == nil {
				out = map[string]string{}
			}
			out[svc] = reason
		}
	}
	return out
}

// MarkServiceFailing records that the provider refused one service of a, which
// is a as the call loaded it. The account's status and its other services are
// left alone. A failure to record it is not fatal: the next call retries.
func MarkServiceFailing(ctx context.Context, s Store, a Account, service, reason string) {
	setServiceError(ctx, s, a, service, reason)
}

// ClearServiceFailing removes a service's failure after a call on it worked. It
// costs nothing unless a, as the caller loaded it, was failing.
func ClearServiceFailing(ctx context.Context, s Store, a Account, service string) {
	setServiceError(ctx, s, a, service, "")
}

func setServiceError(ctx context.Context, s Store, a Account, service, reason string) {
	if s == nil || a.Services[service].LastError == reason {
		return
	}
	_ = s.UpdateAccount(ctx, a.Owner, a.ID, AccountPatch{ServiceError: &ServiceErrorPatch{Service: service, Reason: reason, Grant: a.Services[service].GrantedAt}})
}

// normalizeLook validates and canonicalises the stored color and pattern. Empty
// is allowed (legacy accounts); anything else must be a valid hex and pattern.
func normalizeLook(color, pattern string) (string, string, error) {
	if color != "" {
		c, ok := palette.NormalizeHex(color)
		if !ok {
			return "", "", ErrInvalidColor
		}
		color = c
	}
	if pattern != "" && !palette.ValidPattern(pattern) {
		return "", "", ErrInvalidPattern
	}
	return color, pattern, nil
}
