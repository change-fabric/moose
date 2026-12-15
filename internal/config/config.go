// Package config loads moose.yaml and applies MOOSE_* environment overrides.
// The file holds deployment settings only, never document access rules.
package config

import (
	"bytes"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/change-fabric/moose/internal/drive/core"
	"github.com/change-fabric/moose/internal/redact"
)

// Environments and identity modes.
const (
	EnvDev  = "dev"
	EnvProd = "prod"

	IdentityTSNet        = "tsnet"
	IdentityRelayHeaders = "relay-headers"
	IdentityDev          = "dev"
	IdentityPATOnly      = "pat-only"

	StoreSQLite = "sqlite"
	StoreDynamo = "dynamo"

	ProviderGmail = "gmail"

	// Mail providers named by email.providers.
	MailProviderGoogle    = "google"
	MailProviderMicrosoft = "microsoft"
)

// Config is the full runtime configuration. The common fields apply to every
// server. Each server also has its own section, which is nil unless the file
// sets it; a server calls its own validator (ValidateDrive, ValidateEmail or
// ValidateApprover) and refuses to start when its section is missing or bad.
// Load validates only the common part, so one file may carry the sections of
// servers that run elsewhere.
type Config struct {
	Env      string   `yaml:"env"`
	Tailnet  string   `yaml:"tailnet"`
	Hostname string   `yaml:"hostname"`
	Identity Identity `yaml:"identity"`
	Store    Store    `yaml:"store"`

	Drive    *Drive    `yaml:"drive"`
	Email    *Email    `yaml:"email"`
	Approver *Approver `yaml:"approver"`

	// Env-only settings (secrets and runtime wiring).
	TSAuthKey      string `yaml:"-"`
	TSNetStateDir  string `yaml:"-"`
	BootstrapAdmin string `yaml:"-"`
	RelaySecretARN string `yaml:"-"`
	Listen         string `yaml:"-"`
	DevIdentity    string `yaml:"-"`
}

type Identity struct {
	Mode          string   `yaml:"mode"`
	AllowedLogins []string `yaml:"allowed_logins"`
	AllowedTags   []string `yaml:"allowed_tags"`
}

type Store struct {
	Kind        string `yaml:"kind"`
	SQLitePath  string `yaml:"sqlite_path"`
	DynamoTable string `yaml:"dynamo_table"`
}

// Drive configures moose-drive.
type Drive struct {
	Connectors map[string]ConnectorConfig `yaml:"connectors"`
	Redaction  Redaction                  `yaml:"redaction"`

	// Env-only settings.
	GDriveKeyFile      string `yaml:"-"`
	GDriveKeySecretARN string `yaml:"-"`
}

type ConnectorConfig struct {
	Enabled          bool  `yaml:"enabled"`
	MaxDocumentBytes int64 `yaml:"max_document_bytes"`
}

type Redaction struct {
	Patterns []string `yaml:"patterns"`
	// Presets names vetted pattern sets (email, phone, us_ssn, credit_card)
	// applied before Patterns. Empty by default.
	Presets []string `yaml:"presets"`
}

// Email configures moose-email.
type Email struct {
	Provider string    `yaml:"provider"`
	Send     EmailSend `yaml:"send"`
	// Providers lists the mail providers this deployment offers: google and/or
	// microsoft, at least one. Omitted means [google]. Each has its own
	// secrets. A listed provider is only usable once it is also enabled
	// (Microsoft.Enabled).
	Providers []string `yaml:"providers"`
	// Microsoft configures the Microsoft (Entra, Graph) provider.
	Microsoft EmailMicrosoft `yaml:"microsoft"`
	// SMTPIMAP configures the SMTP and IMAP provider. Nil or disabled means the
	// connect form does not exist and connected smtpimap accounts read as
	// provider_disabled.
	SMTPIMAP *EmailSMTPIMAP `yaml:"smtpimap"`
	// Proton configures the Proton Mail provider (Bridge over SMTP and IMAP).
	Proton EmailProton `yaml:"proton"`
	// Calendar configures the calendar service that shares this account store.
	Calendar EmailCalendar `yaml:"calendar"`
	// BaseURL is the public origin of this deployment (https://moose.example.org).
	// Setting it turns on the Google connect page, whose OAuth redirect URI is
	// BaseURL + /connect/google/callback.
	BaseURL string `yaml:"base_url"`
	// KMSKeyID is the symmetric KMS key that wraps the data keys sealing
	// refresh tokens and stored message snapshots.
	KMSKeyID string `yaml:"kms_key_id"`

	// OAuth settings. Setting any of Owner, RPID or ReceiptPublicKey turns on
	// the OAuth 2.1 authorization server and puts /mcp behind it; then all of
	// them, the service secret and BaseURL are required.
	//
	// Owner is the single tenant owner every token is issued to.
	Owner string `yaml:"owner"`
	// RPID is the WebAuthn relying party id every receipt must carry.
	RPID string `yaml:"rp_id"`
	// ReceiptPublicKey is the PEM public half of the receipt signing key,
	// pinned here so moose-email verifies receipts offline.
	ReceiptPublicKey string `yaml:"receipt_public_key"`
	// ApproverURL is where moose-approver's service API lives; it defaults to BaseURL.
	ApproverURL string `yaml:"approver_url"`

	// AttachBucket is the private S3 bucket email_get_attachment streams into
	// (MOOSE_EMAIL_ATTACH_BUCKET). Empty leaves attachment reads unconfigured.
	AttachBucket string `yaml:"attach_bucket"`

	// Env-only settings (secrets).
	// ApproverSecretARN names the Secrets Manager secret holding the HMAC key
	// shared with moose-approver; ApproverSecret is the dev alternative.
	ApproverSecretARN string `yaml:"-"`
	ApproverSecret    string `yaml:"-"`
	// DevKey is a base64 32-byte key that stands in for KMS in dev (MOOSE_EMAIL_DEV_KEY).
	DevKey string `yaml:"-"`
	// GoogleSecretARN names the Secrets Manager secret holding the tenant's
	// Google OAuth client as JSON {"client_id": ..., "client_secret": ...}.
	GoogleSecretARN string `yaml:"-"`
	// GoogleClientID and GoogleClientSecret are the dev alternative to the secret.
	GoogleClientID     string `yaml:"-"`
	GoogleClientSecret string `yaml:"-"`
}

// EmailMicrosoft configures the Microsoft provider. Enabled defaults to false
// and stays false in the committed config until the acceptance run is recorded.
// MOOSE_EMAIL_MICROSOFT_ENABLED overrides it for one deployment, and true also
// adds microsoft to email.providers. While false, Microsoft accounts that
// are already connected are hidden from tools (status provider_disabled) with
// their credentials kept, and the connect routes answer not found.
type EmailMicrosoft struct {
	Enabled bool `yaml:"enabled"`
	// ClientID is the Entra app registration's application (client) id.
	ClientID string `yaml:"client_id"`
	// ClientSecretRef names the Secrets Manager secret holding the app's client
	// secret, as JSON {"client_secret": ...} or the bare secret string
	// (MOOSE_MICROSOFT_OAUTH_SECRET_ARN overrides it).
	ClientSecretRef string `yaml:"client_secret_ref"`
	// ClientSecret is the dev alternative to the secret (MOOSE_MICROSOFT_CLIENT_SECRET).
	ClientSecret string `yaml:"-"`
}

// EmailSMTPIMAP configures the SMTP and IMAP provider (MOOSE_EMAIL_SMTPIMAP_ENABLED
// and MOOSE_EMAIL_SMTPIMAP_ALLOWED_HOSTS override it). Enabled defaults to false.
// AllowedHosts lists the only hosts a connect may name for SMTP or IMAP; a connect
// naming any other host is refused before any network call.
type EmailSMTPIMAP struct {
	Enabled      bool     `yaml:"enabled"`
	AllowedHosts []string `yaml:"allowed_hosts"`
}

// EmailProton configures the Proton Mail provider (MOOSE_EMAIL_PROTON_ENABLED
// overrides it). Enabled defaults to false and ships false in every committed
// config until the Proton Bridge acceptance run passes; while false, connected
// proton accounts read as provider_disabled and the picker shows Proton as
// coming soon.
type EmailProton struct {
	Enabled bool `yaml:"enabled"`
	// Tailnet reaches Bridge through the owner's tailnet (MOOSE_EMAIL_PROTON_TAILNET).
	// It needs the two SSM parameter names below and limits the dialer to the
	// two gateway endpoints named here. It does not turn Proton on.
	Tailnet bool `yaml:"tailnet"`
	// TailnetIDParam and TailnetSecretParam name the SSM SecureString
	// parameters holding the tailnet OAuth client (MOOSE_EMAIL_PROTON_TAILNET_*_PARAM).
	TailnetIDParam     string `yaml:"tailnet_id_param"`
	TailnetSecretParam string `yaml:"tailnet_secret_param"`
	// The gateway endpoints (MOOSE_EMAIL_PROTON_{IMAP,SMTP}_{HOST,PORT,SECURITY}).
	// Ports are strings so an unset value stays distinguishable.
	IMAPHost     string `yaml:"imap_host"`
	IMAPPort     string `yaml:"imap_port"`
	IMAPSecurity string `yaml:"imap_security"`
	SMTPHost     string `yaml:"smtp_host"`
	SMTPPort     string `yaml:"smtp_port"`
	SMTPSecurity string `yaml:"smtp_security"`
}

// ProtonEnabled reports whether the Proton Mail provider is on.
func (e *Email) ProtonEnabled() bool { return e != nil && e.Proton.Enabled }

// SMTPIMAPEnabled reports whether the SMTP and IMAP provider is on.
func (e *Email) SMTPIMAPEnabled() bool { return e.SMTPIMAP != nil && e.SMTPIMAP.Enabled }

// SMTPIMAPHostAllowed reports whether host is on the smtpimap allowlist. The
// match is exact and case-insensitive; an empty list allows nothing.
func (e *Email) SMTPIMAPHostAllowed(host string) bool {
	if !e.SMTPIMAPEnabled() {
		return false
	}
	h := strings.ToLower(strings.TrimSpace(host))
	for _, a := range e.SMTPIMAP.AllowedHosts {
		if h != "" && strings.ToLower(strings.TrimSpace(a)) == h {
			return true
		}
	}
	return false
}

// EmailCalendar configures moose-calendar, the second MCP server that serves
// the accounts moose-email connected. Enabled defaults to false and stays false
// in the moose-email production config until the calendar acceptance run is
// recorded: while false the authorization server issues tokens for the email
// resource only and the connect page does not offer Grant calendar. The
// moose-calendar binary refuses to serve unless it is true in its own config.
type EmailCalendar struct {
	Enabled bool `yaml:"enabled"`
	// Invite gates live changes to events with attendees.
	Invite EmailCalendarInvite `yaml:"invite"`
}

// EmailCalendarInvite gates live invites (email.calendar.invite.live). It stays
// false until the calendar acceptance run is recorded: while false a fully
// approved create, update or cancel of an event with attendees ends in
// would_apply and nothing reaches the calendar provider. Every live change still
// needs its own passkey approval and fits the shared hourly cap.
type EmailCalendarInvite struct {
	Live bool `yaml:"live"`
}

// EmailSend gates live sending. It stays false until an end-to-end approval
// has been verified.
type EmailSend struct {
	Live bool `yaml:"live"`
}

// Approver configures moose-approver.
type Approver struct {
	RPID   string `yaml:"rp_id"`
	Origin string `yaml:"origin"`
	// Owner is the single tenant owner whose passkeys approve requests and
	// whose requests the service accepts.
	Owner string `yaml:"owner"`
	// SigningKeyID is the asymmetric ECC_NIST_P256 KMS key that signs receipts.
	SigningKeyID string `yaml:"signing_key_id"`
	// KMSKeyID is the symmetric KMS key that wraps the data keys sealing previews.
	KMSKeyID string `yaml:"kms_key_id"`
	// History sets how long approval content and decision metadata are kept.
	History ApproverHistory `yaml:"history"`

	// Env-only settings (secrets).
	// HMACSecretARN names the Secrets Manager secret shared with moose-email
	// that authenticates the service API; HMACSecret is the dev alternative.
	HMACSecretARN string `yaml:"-"`
	HMACSecret    string `yaml:"-"`
	// RevocationTable names moose-email's DynamoDB table. When set, the
	// approver reads workspace-session revocation rows from it directly
	// instead of asking moose-email over HTTPS. Required in prod.
	RevocationTable string `yaml:"-"`
	// EmailFunction names the moose-email Lambda function. When set, the
	// approver invokes it (an asynchronous event carrying only the request id)
	// after committing the approval of a send or an enable, so it runs without
	// the agent. Unset, the approval sweeper is the only trigger.
	EmailFunction string `yaml:"-"`
	// DevKey (base64, 32 bytes) stands in for the symmetric KMS key in dev.
	DevKey string `yaml:"-"`
	// DevSigningKey is a PEM EC private key standing in for the KMS signing key
	// in dev; when empty in dev, an ephemeral key is generated at start.
	DevSigningKey string `yaml:"-"`
}

// History retention bounds, in days (D1).
const (
	DefaultHistoryContentDays  = 90
	DefaultHistoryMetadataDays = 365
	MinHistoryContentDays      = 1
	MaxHistoryContentDays      = 365
	MaxHistoryMetadataDays     = 730
)

// ApproverHistory is approver.history: how long the KMS-sealed content of an
// approval (body, recipients, calendar fields) and its decision metadata
// (kind, account, state, times, outcome) are kept before TTL deletes them.
// Zero means the default.
type ApproverHistory struct {
	ContentDays  int `yaml:"content_days"`
	MetadataDays int `yaml:"metadata_days"`
}

// ContentRetention returns the sealed-content retention, defaulting to 90 days.
func (h ApproverHistory) ContentRetention() time.Duration {
	d := h.ContentDays
	if d == 0 {
		d = DefaultHistoryContentDays
	}
	return time.Duration(d) * 24 * time.Hour
}

// MetadataRetention returns the metadata retention, defaulting to 365 days.
func (h ApproverHistory) MetadataRetention() time.Duration {
	d := h.MetadataDays
	if d == 0 {
		d = DefaultHistoryMetadataDays
	}
	return time.Duration(d) * 24 * time.Hour
}

func (h ApproverHistory) validate() []error {
	var errs []error
	content := h.ContentDays
	if content == 0 {
		content = DefaultHistoryContentDays
	}
	if content < MinHistoryContentDays || content > MaxHistoryContentDays {
		errs = append(errs, fmt.Errorf("approver.history.content_days %d must be between %d and %d", h.ContentDays, MinHistoryContentDays, MaxHistoryContentDays))
	}
	meta := h.MetadataDays
	if meta == 0 {
		meta = DefaultHistoryMetadataDays
	}
	if meta < content || meta > MaxHistoryMetadataDays {
		errs = append(errs, fmt.Errorf("approver.history.metadata_days %d must be between content_days (%d) and %d", h.MetadataDays, content, MaxHistoryMetadataDays))
	}
	return errs
}

// Default returns the built-in defaults. Per-server sections are nil: a
// section exists only when the file asks for it.
func Default() Config {
	return Config{
		Env:           EnvDev,
		Hostname:      "moose",
		Identity:      Identity{Mode: IdentityTSNet},
		Store:         Store{Kind: StoreSQLite, SQLitePath: "/data/moose.db"},
		TSNetStateDir: "/data/tsnet",
	}
}

// Load reads the file named by MOOSE_CONFIG (if set), applies env overrides
// via getenv, and validates the common settings. Callers then validate their
// own section.
func Load(getenv func(string) string) (Config, error) {
	cfg := Default()
	if path := getenv("MOOSE_CONFIG"); path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return Config{}, fmt.Errorf("config: read %s: %w", path, err)
		}
		if err := Parse(b, &cfg); err != nil {
			return Config{}, fmt.Errorf("config: %s: %w", path, err)
		}
	}
	if err := applyEnv(&cfg, getenv); err != nil {
		return Config{}, err
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// Parse decodes YAML onto cfg, rejecting unknown keys.
func Parse(b []byte, cfg *Config) error {
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(cfg); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

func applyEnv(cfg *Config, getenv func(string) string) error {
	var errs []error
	setBool := func(dst *bool, key string) {
		switch strings.ToLower(strings.TrimSpace(getenv(key))) {
		case "":
		case "true", "1":
			*dst = true
		case "false", "0":
			*dst = false
		default:
			errs = append(errs, fmt.Errorf("config: %s must be true, false, 1 or 0", key))
		}
	}
	set := func(dst *string, key string) {
		if v := getenv(key); v != "" {
			*dst = v
		}
	}
	set(&cfg.Env, "MOOSE_ENV")
	set(&cfg.TSAuthKey, "TS_AUTHKEY")
	set(&cfg.TSNetStateDir, "MOOSE_TSNET_STATE_DIR")
	set(&cfg.BootstrapAdmin, "MOOSE_BOOTSTRAP_ADMIN")
	set(&cfg.RelaySecretARN, "MOOSE_RELAY_SECRET_ARN")
	set(&cfg.Listen, "MOOSE_LISTEN")
	set(&cfg.DevIdentity, "MOOSE_DEV_IDENTITY")
	if cfg.Drive != nil {
		set(&cfg.Drive.GDriveKeyFile, "MOOSE_GDRIVE_KEY_FILE")
		set(&cfg.Drive.GDriveKeySecretARN, "MOOSE_GDRIVE_KEY_SECRET_ARN")
	}
	if cfg.Email != nil {
		set(&cfg.Email.BaseURL, "MOOSE_EMAIL_BASE_URL")
		set(&cfg.Email.KMSKeyID, "MOOSE_EMAIL_KMS_KEY_ID")
		set(&cfg.Email.AttachBucket, "MOOSE_EMAIL_ATTACH_BUCKET")
		set(&cfg.Email.DevKey, "MOOSE_EMAIL_DEV_KEY")
		set(&cfg.Email.Owner, "MOOSE_EMAIL_OWNER")
		set(&cfg.Email.RPID, "MOOSE_EMAIL_RP_ID")
		set(&cfg.Email.ReceiptPublicKey, "MOOSE_EMAIL_RECEIPT_PUBLIC_KEY")
		set(&cfg.Email.ApproverURL, "MOOSE_EMAIL_APPROVER_URL")
		set(&cfg.Email.ApproverSecretARN, "MOOSE_EMAIL_APPROVER_SECRET_ARN")
		set(&cfg.Email.ApproverSecret, "MOOSE_EMAIL_APPROVER_SECRET")
		set(&cfg.Email.GoogleSecretARN, "MOOSE_GOOGLE_OAUTH_SECRET_ARN")
		set(&cfg.Email.GoogleClientID, "MOOSE_GOOGLE_CLIENT_ID")
		set(&cfg.Email.GoogleClientSecret, "MOOSE_GOOGLE_CLIENT_SECRET")
		set(&cfg.Email.Microsoft.ClientID, "MOOSE_MICROSOFT_CLIENT_ID")
		set(&cfg.Email.Microsoft.ClientSecretRef, "MOOSE_MICROSOFT_OAUTH_SECRET_ARN")
		set(&cfg.Email.Microsoft.ClientSecret, "MOOSE_MICROSOFT_CLIENT_SECRET")
		setBool(&cfg.Email.Microsoft.Enabled, "MOOSE_EMAIL_MICROSOFT_ENABLED")
		// The variable alone turns Microsoft on, so it lists the provider too. A
		// config file that enables it without listing it still fails validation.
		if strings.TrimSpace(getenv("MOOSE_EMAIL_MICROSOFT_ENABLED")) != "" && cfg.Email.Microsoft.Enabled && !cfg.Email.HasProvider(MailProviderMicrosoft) {
			cfg.Email.Providers = append(cfg.Email.ProviderList(), MailProviderMicrosoft)
		}
		setBool(&cfg.Email.Send.Live, "MOOSE_EMAIL_SEND_LIVE")
		setBool(&cfg.Email.Proton.Enabled, "MOOSE_EMAIL_PROTON_ENABLED")
		setBool(&cfg.Email.Proton.Tailnet, "MOOSE_EMAIL_PROTON_TAILNET")
		set(&cfg.Email.Proton.TailnetIDParam, "MOOSE_EMAIL_PROTON_TAILNET_ID_PARAM")
		set(&cfg.Email.Proton.TailnetSecretParam, "MOOSE_EMAIL_PROTON_TAILNET_SECRET_PARAM")
		set(&cfg.Email.Proton.IMAPHost, "MOOSE_EMAIL_PROTON_IMAP_HOST")
		set(&cfg.Email.Proton.IMAPPort, "MOOSE_EMAIL_PROTON_IMAP_PORT")
		set(&cfg.Email.Proton.IMAPSecurity, "MOOSE_EMAIL_PROTON_IMAP_SECURITY")
		set(&cfg.Email.Proton.SMTPHost, "MOOSE_EMAIL_PROTON_SMTP_HOST")
		set(&cfg.Email.Proton.SMTPPort, "MOOSE_EMAIL_PROTON_SMTP_PORT")
		set(&cfg.Email.Proton.SMTPSecurity, "MOOSE_EMAIL_PROTON_SMTP_SECURITY")
		setBool(&cfg.Email.Calendar.Invite.Live, "MOOSE_CALENDAR_INVITE_LIVE")
		if getenv("MOOSE_EMAIL_SMTPIMAP_ENABLED") != "" || getenv("MOOSE_EMAIL_SMTPIMAP_ALLOWED_HOSTS") != "" {
			if cfg.Email.SMTPIMAP == nil {
				cfg.Email.SMTPIMAP = &EmailSMTPIMAP{}
			}
			setBool(&cfg.Email.SMTPIMAP.Enabled, "MOOSE_EMAIL_SMTPIMAP_ENABLED")
			if v := getenv("MOOSE_EMAIL_SMTPIMAP_ALLOWED_HOSTS"); v != "" {
				cfg.Email.SMTPIMAP.AllowedHosts = nil
				for _, h := range strings.Split(v, ",") {
					if h = strings.TrimSpace(h); h != "" {
						cfg.Email.SMTPIMAP.AllowedHosts = append(cfg.Email.SMTPIMAP.AllowedHosts, h)
					}
				}
			}
		}
	}
	if cfg.Approver != nil {
		set(&cfg.Approver.RPID, "MOOSE_APPROVER_RP_ID")
		set(&cfg.Approver.Origin, "MOOSE_APPROVER_ORIGIN")
		set(&cfg.Approver.Owner, "MOOSE_APPROVER_OWNER")
		set(&cfg.Approver.SigningKeyID, "MOOSE_APPROVER_SIGNING_KEY_ID")
		set(&cfg.Approver.KMSKeyID, "MOOSE_APPROVER_KMS_KEY_ID")
		set(&cfg.Approver.HMACSecretARN, "MOOSE_APPROVER_HMAC_SECRET_ARN")
		set(&cfg.Approver.HMACSecret, "MOOSE_APPROVER_HMAC_SECRET")
		set(&cfg.Approver.RevocationTable, "MOOSE_APPROVER_REVOCATION_TABLE")
		set(&cfg.Approver.EmailFunction, "MOOSE_APPROVER_EMAIL_FUNCTION")
		set(&cfg.Approver.DevKey, "MOOSE_APPROVER_DEV_KEY")
		set(&cfg.Approver.DevSigningKey, "MOOSE_APPROVER_DEV_SIGNING_KEY")
	}
	if v := getenv("MOOSE_DYNAMO_TABLE"); v != "" {
		cfg.Store.DynamoTable = v
	}
	return errors.Join(errs...)
}

// Validate checks the common settings and the production safety rules.
// Per-server sections are checked by ValidateDrive, ValidateEmail and
// ValidateApprover.
func (c Config) Validate() error {
	var errs []error
	switch c.Env {
	case EnvDev, EnvProd:
	default:
		errs = append(errs, fmt.Errorf("env must be dev or prod, got %q", c.Env))
	}
	switch c.Identity.Mode {
	case IdentityTSNet, IdentityRelayHeaders, IdentityDev, IdentityPATOnly:
	default:
		errs = append(errs, fmt.Errorf("identity.mode %q is not one of tsnet, relay-headers, dev, pat-only", c.Identity.Mode))
	}
	switch c.Store.Kind {
	case StoreSQLite:
		if c.Store.SQLitePath == "" {
			errs = append(errs, errors.New("store.sqlite_path is required for sqlite"))
		}
	case StoreDynamo:
		if c.Store.DynamoTable == "" {
			errs = append(errs, errors.New("store.dynamo_table (or MOOSE_DYNAMO_TABLE) is required for dynamo"))
		}
	default:
		errs = append(errs, fmt.Errorf("store.kind %q is not sqlite or dynamo", c.Store.Kind))
	}
	for _, tag := range c.Identity.AllowedTags {
		if !core.IsTag(tag) {
			errs = append(errs, fmt.Errorf("identity.allowed_tags entry %q must start with tag:", tag))
		}
	}
	if c.Identity.Mode == IdentityDev && c.DevIdentity == "" {
		errs = append(errs, errors.New("identity.mode dev requires MOOSE_DEV_IDENTITY"))
	}
	if c.Env == EnvProd {
		if c.Listen != "" {
			errs = append(errs, errors.New("MOOSE_LISTEN (plain-HTTP dev listener) is refused when env is prod"))
		}
		if c.Identity.Mode == IdentityDev {
			errs = append(errs, errors.New("identity.mode dev is refused when env is prod"))
		}
		if c.DevIdentity != "" {
			errs = append(errs, errors.New("MOOSE_DEV_IDENTITY is refused when env is prod"))
		}
	}
	return joinErrs(errs)
}

// ValidateDrive checks the drive: section, which moose-drive requires.
func (c Config) ValidateDrive() error {
	d := c.Drive
	if d == nil {
		return errors.New("config: the drive: section is required by the Drive server")
	}
	var errs []error
	if _, err := redact.New(d.Redaction.Patterns, d.Redaction.Presets); err != nil {
		errs = append(errs, fmt.Errorf("drive.redaction: %v", err))
	}
	for id, cc := range d.Connectors {
		if cc.MaxDocumentBytes < 0 {
			errs = append(errs, fmt.Errorf("drive.connectors.%s.max_document_bytes must not be negative", id))
		}
	}
	return joinErrs(errs)
}

// ValidateEmail checks the email: section, which moose-email requires.
func (c Config) ValidateEmail() error {
	e := c.Email
	if e == nil {
		return errors.New("config: the email: section is required by the email server")
	}
	var errs []error
	if e.Provider != ProviderGmail {
		errs = append(errs, fmt.Errorf("email.provider %q is not %s", e.Provider, ProviderGmail))
	}
	errs = append(errs, e.validateProviders()...)
	if e.SMTPIMAPEnabled() && len(e.SMTPIMAP.AllowedHosts) == 0 && c.Env == EnvProd {
		errs = append(errs, errors.New("email.smtpimap.allowed_hosts (or MOOSE_EMAIL_SMTPIMAP_ALLOWED_HOSTS) is required when email.smtpimap.enabled is true and env is prod"))
	}
	if e.BaseURL != "" {
		errs = append(errs, c.validateEmailConnect()...)
	}
	if e.OAuthEnabled() {
		errs = append(errs, c.validateEmailOAuth()...)
	} else if c.Env == EnvProd && e.BaseURL != "" {
		errs = append(errs, errors.New("email.owner, email.rp_id and email.receipt_public_key are required when env is prod: a public /mcp needs the OAuth server"))
	}
	return joinErrs(errs)
}

// ValidateCalendar checks what moose-calendar requires. It shares the email:
// section (the account store, the public origin the tokens are issued for) and
// refuses to start unless email.calendar.enabled is true, so a deployment that
// has not accepted calendar cannot serve it by accident. Without a public
// origin it serves unauthenticated, which only dev with a dev identity allows.
func (c Config) ValidateCalendar() error {
	e := c.Email
	if e == nil {
		return errors.New("config: the email: section is required by the calendar server (it shares the account store)")
	}
	var errs []error
	if !e.Calendar.Enabled {
		errs = append(errs, errors.New("email.calendar.enabled is false: set it to true to serve moose-calendar"))
	}
	switch {
	case e.BaseURL == "" && c.Env == EnvProd:
		errs = append(errs, errors.New("email.base_url is required when env is prod: it is the issuer and the /calendar/mcp resource"))
	case e.BaseURL == "":
		if c.DevIdentity == "" {
			errs = append(errs, errors.New("set email.base_url, or a dev identity to serve /calendar/mcp without OAuth in dev"))
		}
	default:
		u, err := url.Parse(e.BaseURL)
		switch {
		case err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http"):
			errs = append(errs, fmt.Errorf("email.base_url %q must be an http(s) origin", e.BaseURL))
		case u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.Fragment != "":
			errs = append(errs, fmt.Errorf("email.base_url %q must be an origin with no path", e.BaseURL))
		case c.Env == EnvProd && u.Scheme != "https":
			errs = append(errs, fmt.Errorf("email.base_url %q must start with https:// when env is prod", e.BaseURL))
		}
	}
	return joinErrs(errs)
}

// ProviderList returns the configured providers, google when none are named.
func (e *Email) ProviderList() []string {
	if len(e.Providers) == 0 {
		return []string{MailProviderGoogle}
	}
	return e.Providers
}

// HasProvider reports whether name is in email.providers.
func (e *Email) HasProvider(name string) bool {
	for _, p := range e.ProviderList() {
		if p == name {
			return true
		}
	}
	return false
}

// MicrosoftEnabled reports whether the Microsoft provider is listed and on.
func (e *Email) MicrosoftEnabled() bool {
	return e.Microsoft.Enabled && e.HasProvider(MailProviderMicrosoft)
}

// validateProviders checks email.providers and email.microsoft.enabled.
func (e *Email) validateProviders() []error {
	var errs []error
	seen := map[string]bool{}
	for _, p := range e.Providers {
		switch {
		case p != MailProviderGoogle && p != MailProviderMicrosoft:
			errs = append(errs, fmt.Errorf("email.providers entry %q is not %s or %s", p, MailProviderGoogle, MailProviderMicrosoft))
		case seen[p]:
			errs = append(errs, fmt.Errorf("email.providers lists %q twice", p))
		}
		seen[p] = true
	}
	if e.Providers != nil && len(e.Providers) == 0 {
		errs = append(errs, errors.New("email.providers needs at least one of google, microsoft"))
	}
	if e.Microsoft.Enabled && !e.HasProvider(MailProviderMicrosoft) {
		errs = append(errs, errors.New("email.microsoft.enabled is true but email.providers does not list microsoft"))
	}
	return errs
}

// OAuthEnabled reports whether the OAuth authorization server is configured.
func (e *Email) OAuthEnabled() bool {
	return e.Owner != "" || e.RPID != "" || e.ReceiptPublicKey != ""
}

// validateEmailOAuth checks what the authorization server and the protected
// /mcp need: the public origin, the owner, the pinned receipt key and the
// shared secret for the service API.
func (c Config) validateEmailOAuth() []error {
	e := c.Email
	var errs []error
	if e.BaseURL == "" {
		errs = append(errs, errors.New("email.base_url is required for OAuth (it is the issuer and the /mcp resource)"))
	}
	if e.Owner == "" {
		errs = append(errs, errors.New("email.owner is required for OAuth"))
	}
	if e.RPID == "" {
		errs = append(errs, errors.New("email.rp_id is required for OAuth"))
	}
	if blk, _ := pem.Decode([]byte(e.ReceiptPublicKey)); blk == nil || blk.Type != "PUBLIC KEY" {
		errs = append(errs, errors.New("email.receipt_public_key must be a PEM PUBLIC KEY"))
	}
	if e.ApproverURL != "" {
		if u, err := url.Parse(e.ApproverURL); err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
			errs = append(errs, fmt.Errorf("email.approver_url %q must be an http(s) URL", e.ApproverURL))
		}
	}
	switch {
	case e.ApproverSecretARN == "" && e.ApproverSecret == "":
		errs = append(errs, errors.New("MOOSE_EMAIL_APPROVER_SECRET_ARN (or MOOSE_EMAIL_APPROVER_SECRET in dev) is required for OAuth"))
	case e.ApproverSecretARN != "" && e.ApproverSecret != "":
		errs = append(errs, errors.New("set MOOSE_EMAIL_APPROVER_SECRET_ARN or MOOSE_EMAIL_APPROVER_SECRET, not both"))
	case e.ApproverSecret != "" && len(e.ApproverSecret) < 32:
		errs = append(errs, errors.New("MOOSE_EMAIL_APPROVER_SECRET must be at least 32 characters"))
	}
	if c.Env == EnvProd && e.ApproverSecret != "" {
		errs = append(errs, errors.New("MOOSE_EMAIL_APPROVER_SECRET is refused when env is prod; use MOOSE_EMAIL_APPROVER_SECRET_ARN"))
	}
	return errs
}

// validateEmailConnect checks what the Google connect page needs: a public
// origin, a key to seal tokens with, and the Google OAuth client.
func (c Config) validateEmailConnect() []error {
	e := c.Email
	var errs []error
	u, err := url.Parse(e.BaseURL)
	switch {
	case err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http"):
		errs = append(errs, fmt.Errorf("email.base_url %q must be an http(s) origin", e.BaseURL))
	case u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.Fragment != "":
		errs = append(errs, fmt.Errorf("email.base_url %q must be an origin with no path", e.BaseURL))
	case c.Env == EnvProd && u.Scheme != "https":
		errs = append(errs, fmt.Errorf("email.base_url %q must start with https:// when env is prod", e.BaseURL))
	}
	switch {
	case e.KMSKeyID == "" && e.DevKey == "":
		errs = append(errs, errors.New("email.kms_key_id (or MOOSE_EMAIL_DEV_KEY in dev) is required to seal tokens"))
	case e.KMSKeyID != "" && e.DevKey != "":
		errs = append(errs, errors.New("set email.kms_key_id or MOOSE_EMAIL_DEV_KEY, not both"))
	case e.DevKey != "":
		if k, err := base64.StdEncoding.DecodeString(e.DevKey); err != nil || len(k) != 32 {
			errs = append(errs, errors.New("MOOSE_EMAIL_DEV_KEY must be 32 bytes, base64 encoded"))
		}
	}
	hasPair := e.GoogleClientID != "" && e.GoogleClientSecret != ""
	switch {
	case !e.HasProvider(MailProviderGoogle):
		// Google is not offered: no Google client is needed.
	case e.GoogleSecretARN == "" && !hasPair:
		errs = append(errs, errors.New("MOOSE_GOOGLE_OAUTH_SECRET_ARN (or MOOSE_GOOGLE_CLIENT_ID and MOOSE_GOOGLE_CLIENT_SECRET in dev) is required"))
	case e.GoogleSecretARN != "" && (e.GoogleClientID != "" || e.GoogleClientSecret != ""):
		errs = append(errs, errors.New("set MOOSE_GOOGLE_OAUTH_SECRET_ARN or the client id and secret, not both"))
	}
	if e.MicrosoftEnabled() {
		errs = append(errs, c.validateMicrosoftCredentials()...)
	}
	if c.Env == EnvProd {
		if e.DevKey != "" {
			errs = append(errs, errors.New("MOOSE_EMAIL_DEV_KEY is refused when env is prod"))
		}
		if e.GoogleClientSecret != "" {
			errs = append(errs, errors.New("MOOSE_GOOGLE_CLIENT_SECRET is refused when env is prod; use MOOSE_GOOGLE_OAUTH_SECRET_ARN"))
		}
	}
	return errs
}

// validateMicrosoftCredentials checks the Entra client an enabled Microsoft
// provider connects with: a client id and exactly one source for the secret.
func (c Config) validateMicrosoftCredentials() []error {
	m := c.Email.Microsoft
	var errs []error
	if m.ClientID == "" {
		errs = append(errs, errors.New("email.microsoft.client_id (or MOOSE_MICROSOFT_CLIENT_ID) is required when email.microsoft.enabled is true"))
	}
	switch {
	case m.ClientSecretRef == "" && m.ClientSecret == "":
		errs = append(errs, errors.New("email.microsoft.client_secret_ref (MOOSE_MICROSOFT_OAUTH_SECRET_ARN, or MOOSE_MICROSOFT_CLIENT_SECRET in dev) is required when email.microsoft.enabled is true"))
	case m.ClientSecretRef != "" && m.ClientSecret != "":
		errs = append(errs, errors.New("set email.microsoft.client_secret_ref or MOOSE_MICROSOFT_CLIENT_SECRET, not both"))
	}
	if c.Env == EnvProd && m.ClientSecret != "" {
		errs = append(errs, errors.New("MOOSE_MICROSOFT_CLIENT_SECRET is refused when env is prod; use email.microsoft.client_secret_ref"))
	}
	return errs
}

// ValidateApprover checks the approver: section, which moose-approver requires.
func (c Config) ValidateApprover() error {
	a := c.Approver
	if a == nil {
		return errors.New("config: the approver: section is required by the approver server")
	}
	var errs []error
	if a.RPID == "" {
		errs = append(errs, errors.New("approver.rp_id is required"))
	}
	switch {
	case a.Origin == "":
		errs = append(errs, errors.New("approver.origin is required"))
	case c.Env == EnvProd && !strings.HasPrefix(a.Origin, "https://"):
		errs = append(errs, fmt.Errorf("approver.origin %q must start with https:// when env is prod", a.Origin))
	}
	errs = append(errs, a.History.validate()...)
	return joinErrs(errs)
}

// ValidateApproverServe checks what moose-approver needs to serve requests, on
// top of ValidateApprover: the owner, a receipt signing key, a key to seal
// previews and the service API secret. Production takes the keys from KMS and
// the secret from Secrets Manager and refuses the dev alternatives.
func (c Config) ValidateApproverServe() error {
	if err := c.ValidateApprover(); err != nil {
		return err
	}
	a := c.Approver
	var errs []error
	if a.Owner == "" {
		errs = append(errs, errors.New("approver.owner (or MOOSE_APPROVER_OWNER) is required"))
	}
	if u, err := url.Parse(a.Origin); err != nil || u.Host == "" || u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.Fragment != "" {
		errs = append(errs, fmt.Errorf("approver.origin %q must be an origin with no path", a.Origin))
	}
	switch {
	case a.KMSKeyID == "" && a.DevKey == "":
		errs = append(errs, errors.New("approver.kms_key_id (or MOOSE_APPROVER_DEV_KEY in dev) is required to seal previews"))
	case a.KMSKeyID != "" && a.DevKey != "":
		errs = append(errs, errors.New("set approver.kms_key_id or MOOSE_APPROVER_DEV_KEY, not both"))
	case a.DevKey != "":
		if k, err := base64.StdEncoding.DecodeString(a.DevKey); err != nil || len(k) != 32 {
			errs = append(errs, errors.New("MOOSE_APPROVER_DEV_KEY must be 32 bytes, base64 encoded"))
		}
	}
	if a.SigningKeyID != "" && a.DevSigningKey != "" {
		errs = append(errs, errors.New("set approver.signing_key_id or MOOSE_APPROVER_DEV_SIGNING_KEY, not both"))
	}
	switch {
	case a.HMACSecretARN == "" && a.HMACSecret == "":
		errs = append(errs, errors.New("MOOSE_APPROVER_HMAC_SECRET_ARN (or MOOSE_APPROVER_HMAC_SECRET in dev) is required"))
	case a.HMACSecretARN != "" && a.HMACSecret != "":
		errs = append(errs, errors.New("set MOOSE_APPROVER_HMAC_SECRET_ARN or MOOSE_APPROVER_HMAC_SECRET, not both"))
	case a.HMACSecret != "" && len(a.HMACSecret) < 32:
		errs = append(errs, errors.New("MOOSE_APPROVER_HMAC_SECRET must be at least 32 characters"))
	}
	if c.Env == EnvProd {
		if a.SigningKeyID == "" {
			errs = append(errs, errors.New("approver.signing_key_id is required when env is prod"))
		}
		if a.KMSKeyID == "" || a.DevKey != "" || a.DevSigningKey != "" || a.HMACSecret != "" {
			errs = append(errs, errors.New("prod needs approver.kms_key_id and MOOSE_APPROVER_HMAC_SECRET_ARN, and refuses the MOOSE_APPROVER_DEV_* and MOOSE_APPROVER_HMAC_SECRET settings"))
		}
		if a.RevocationTable == "" {
			errs = append(errs, errors.New("MOOSE_APPROVER_REVOCATION_TABLE is required when env is prod"))
		}
	}
	return joinErrs(errs)
}

func joinErrs(errs []error) error {
	if len(errs) == 0 {
		return nil
	}
	return fmt.Errorf("config: %w", errors.Join(errs...))
}
