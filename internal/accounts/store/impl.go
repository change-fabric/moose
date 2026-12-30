package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"sort"
	"strings"
	"time"
)

// impl implements Store on any Backend.
type impl struct {
	b   Backend
	now func() time.Time
}

// New returns a Store over b.
func New(b Backend) Store { return NewWithClock(b, time.Now) }

// NewWithClock is New with an injectable clock, for tests.
func NewWithClock(b Backend, now func() time.Time) Store { return &impl{b: b, now: now} }

func (s *impl) Close() error { return s.b.Close() }

// ttlSetter is implemented by records that expose the retention deadline the
// store set on their row.
type ttlSetter interface{ setTTL(time.Time) }

func (c *AuthCode) setTTL(t time.Time)        { c.TTL = t }
func (c *Session) setTTL(t time.Time)         { c.TTL = t }
func (c *ConnectState) setTTL(t time.Time)    { c.TTL = t }
func (c *AuthTxn) setTTL(t time.Time)         { c.TTL = t }
func (a *Approval) setTTL(t time.Time)        { a.TTL = t }
func (r *SendRow) setTTL(t time.Time)         { r.TTL = t }
func (r *ContactBatchRow) setTTL(t time.Time) { r.TTL = t }
func (e *AuditEvent) setTTL(t time.Time)      { e.ExpiresAt = t }

// upgrader is implemented by records that normalise older stored forms on read.
type upgrader interface{ upgrade() }

func decode[T any](it Item) (T, error) {
	var v T
	if err := json.Unmarshal(it.Data, &v); err != nil {
		return v, fmt.Errorf("emailstore: decode %s/%s: %w", it.PK, it.SK, err)
	}
	if u, ok := any(&v).(upgrader); ok {
		u.upgrade()
	}
	if t, ok := any(&v).(ttlSetter); ok {
		t.setTTL(it.TTL)
	}
	return v, nil
}

func encode(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		// Every stored record is a plain struct of marshalable fields.
		panic(fmt.Sprintf("emailstore: encode %T: %v", v, err))
	}
	return b
}

// load reads and decodes the row at pk/sk, or returns ErrNotFound.
func load[T any](ctx context.Context, b Backend, pk, sk string) (T, Item, error) {
	var zero T
	it, ok, err := b.Get(ctx, pk, sk)
	if err != nil {
		return zero, Item{}, err
	}
	if !ok {
		return zero, Item{}, ErrNotFound
	}
	v, err := decode[T](it)
	return v, it, err
}

// errSkip tells modify to return the record without writing it.
var errSkip = errors.New("emailstore: skip write")

// modify is a read-modify-write of one row, conditional on its version, retried
// when another writer got there first. If fn returns an error the row is not
// written and modify returns the record as fn left it with that error (errSkip
// means no error).
func modify[T any](ctx context.Context, b Backend, pk, sk string, fn func(*T) error) (T, error) {
	return modifyWith(ctx, b, pk, sk, fn, nil)
}

// modifyWith is modify with extra writes derived from the updated record, made
// in the same transaction as the row (the outbox row of a ledger transition).
func modifyWith[T any](ctx context.Context, b Backend, pk, sk string, fn func(*T) error, extra func(T) []Op) (T, error) {
	return modifyIndexed(ctx, b, pk, sk, fn, extra, nil)
}

// modifyIndexed is modifyWith that also recomputes the row's index key from
// the updated record, when g1 is set.
func modifyIndexed[T any](ctx context.Context, b Backend, pk, sk string, fn func(*T) error, extra func(T) []Op, g1 func(T) string) (T, error) {
	var zero T
	for range 10 {
		it, ok, err := b.Get(ctx, pk, sk)
		if err != nil {
			return zero, err
		}
		if !ok {
			return zero, ErrNotFound
		}
		v, err := decode[T](it)
		if err != nil {
			return zero, err
		}
		if err := fn(&v); err != nil {
			if errors.Is(err, errSkip) {
				return v, nil
			}
			return v, err
		}
		next := it
		next.Data = encode(v)
		next.Ver = it.Ver + 1
		if g1 != nil {
			next.G1 = g1(v)
		}
		ops := []Op{{Kind: OpPut, Item: next, Cond: Cond{Kind: CondVer, Ver: it.Ver}}}
		if extra != nil {
			ops = append(ops, extra(v)...)
		}
		err = b.Transact(ctx, ops)
		if _, lost := condIndex(err); lost {
			continue
		}
		if err != nil {
			return zero, err
		}
		return decode[T](next)
	}
	return zero, fmt.Errorf("%w: too much contention on %s/%s", ErrConflict, pk, sk)
}

func secs(t time.Time) time.Time { return t.UTC().Truncate(time.Second) }

// ---- accounts ----

func ownerPK(owner string) string { return "OWNER#" + owner }
func acctSK(id string) string     { return "ACCT#" + id }
func nickSK(slug string) string   { return "NICK#" + slug }

const defaultSK = "DEFAULT"

func addrKey(owner, address string) string {
	return "ADDR#" + owner + "#" + strings.ToLower(strings.TrimSpace(address))
}

type pointer struct {
	AccountID string `json:"account_id"`
}

func (s *impl) CreateAccount(ctx context.Context, a Account) error {
	if a.Owner == "" || a.ID == "" || a.Address == "" {
		return errors.New("emailstore: account needs owner, id and address")
	}
	display, slug, err := NormalizeNickname(a.Nickname)
	if err != nil {
		return err
	}
	a.Nickname = display
	if a.Color, a.Pattern, err = normalizeLook(a.Color, a.Pattern); err != nil {
		return err
	}
	now := s.now().UTC()
	if a.Created.IsZero() {
		a.Created = now
	}
	a.upgrade()
	a.Updated = now
	if a.Status == "" {
		a.Status = StatusOK
	}
	ops := []Op{
		{Kind: OpPut, Cond: Cond{Kind: CondAbsent}, Item: Item{
			PK: ownerPK(a.Owner), SK: acctSK(a.ID), G1: addrKey(a.Owner, a.Address), Data: encode(a)}},
		{Kind: OpPut, Cond: Cond{Kind: CondAbsent}, Item: Item{
			PK: ownerPK(a.Owner), SK: nickSK(slug), Data: encode(pointer{a.ID})}},
	}
	if a.IsDefault {
		ops = append(ops, Op{Kind: OpPut, Item: Item{PK: ownerPK(a.Owner), SK: defaultSK, Data: encode(pointer{a.ID})}})
	}
	err = s.b.Transact(ctx, ops)
	if i, failed := condIndex(err); failed {
		if i == 0 {
			return ErrConflict
		}
		return ErrNicknameTaken
	}
	return err
}

func (s *impl) UpdateAccount(ctx context.Context, owner, id string, p AccountPatch) error {
	wantNick := ""
	if p.Nickname != nil {
		display, _, err := NormalizeNickname(*p.Nickname)
		if err != nil {
			return err
		}
		wantNick = display
	}
	if p.Signature != nil {
		sig, err := NormalizeSignature(*p.Signature)
		if err != nil {
			return err
		}
		p.Signature = &sig
	}
	if p.Color != nil || p.Pattern != nil {
		var c, pt string
		if p.Color != nil {
			c = *p.Color
		}
		if p.Pattern != nil {
			pt = *p.Pattern
		}
		nc, np, err := normalizeLook(c, pt)
		if err != nil {
			return err
		}
		if p.Color != nil {
			p.Color = &nc
		}
		if p.Pattern != nil {
			p.Pattern = &np
		}
	}
	for range 10 {
		old, it, err := load[Account](ctx, s.b, ownerPK(owner), acctSK(id))
		if err != nil {
			return err
		}
		next := old
		applyPatch(&next, p, wantNick)
		next.Updated = s.now().UTC()
		it.Data = encode(next)
		it.G1 = addrKey(next.Owner, next.Address)
		it.Ver++
		ops := []Op{{Kind: OpPut, Item: it, Cond: Cond{Kind: CondVer, Ver: it.Ver - 1}}}
		_, oldSlug, _ := NormalizeNickname(old.Nickname)
		_, slug, _ := NormalizeNickname(next.Nickname)
		if oldSlug != slug {
			ops = append(ops,
				Op{Kind: OpPut, Cond: Cond{Kind: CondAbsent}, Item: Item{PK: ownerPK(owner), SK: nickSK(slug), Data: encode(pointer{id})}},
				Op{Kind: OpDelete, Item: Item{PK: ownerPK(owner), SK: nickSK(oldSlug)}})
		}
		err = s.b.Transact(ctx, ops)
		if i, failed := condIndex(err); failed {
			if i == 1 {
				return ErrNicknameTaken
			}
			continue // lost the version race; reload
		}
		return err
	}
	return fmt.Errorf("%w: too much contention on account %s", ErrConflict, id)
}

// applyPatch copies the fields p sets onto a. It never touches the credential.
func applyPatch(a *Account, p AccountPatch, nickname string) {
	if p.Nickname != nil {
		a.Nickname = nickname
	}
	if p.Groups != nil {
		a.Groups = *p.Groups
	}
	if p.ColorIndex != nil {
		a.ColorIndex = *p.ColorIndex
	}
	if p.Color != nil {
		a.Color = *p.Color
	}
	if p.Pattern != nil {
		a.Pattern = *p.Pattern
	}
	if p.HourlyCap != nil {
		a.HourlyCap = *p.HourlyCap
	}
	if p.SendEnabled != nil {
		a.SendEnabled = *p.SendEnabled
	}
	if p.InviteEnabled != nil {
		a.InviteEnabled = *p.InviteEnabled
	}
	if p.Signature != nil {
		a.Signature = *p.Signature
	}
	if p.Status != nil {
		a.Status = *p.Status
	}
	if p.LastError != nil {
		a.LastError = *p.LastError
	}
	if p.LastSyncAt != nil {
		t := *p.LastSyncAt
		a.LastSyncAt = &t
	}
	if p.DisplayName != nil {
		a.DisplayName = *p.DisplayName
	}
	if p.Address != nil {
		a.Address = *p.Address
	}
	if p.ProviderUID != nil {
		a.ProviderUID = *p.ProviderUID
	}
	if p.Caps != nil {
		a.Caps = *p.Caps
	}
	if p.Scopes != nil {
		a.Scopes = *p.Scopes
	}
	if p.Services != nil {
		a.Services = *p.Services
	}
	if e := p.ServiceError; e != nil {
		if g, ok := a.Services[e.Service]; ok && g.GrantedAt.Equal(e.Grant) {
			g.LastError = e.Reason
			a.Services = maps.Clone(a.Services)
			a.Services[e.Service] = g
		}
	}
}

func (s *impl) SetAccountCredential(ctx context.Context, owner, id string, cred []byte, expectVersion int64) error {
	if len(cred) == 0 {
		return errors.New("emailstore: credential must not be empty")
	}
	_, err := modify(ctx, s.b, ownerPK(owner), acctSK(id), func(a *Account) error {
		if a.Version != expectVersion {
			return fmt.Errorf("%w: credential version is %d, caller read %d", ErrConflict, a.Version, expectVersion)
		}
		a.RefreshToken = append([]byte(nil), cred...)
		a.Version++
		a.Updated = s.now().UTC()
		return nil
	})
	return err
}

func (s *impl) defaultID(ctx context.Context, owner string) (string, error) {
	p, _, err := load[pointer](ctx, s.b, ownerPK(owner), defaultSK)
	if errors.Is(err, ErrNotFound) {
		return "", nil
	}
	return p.AccountID, err
}

func (s *impl) GetAccount(ctx context.Context, owner, id string) (Account, error) {
	a, _, err := load[Account](ctx, s.b, ownerPK(owner), acctSK(id))
	if err != nil {
		return Account{}, err
	}
	def, err := s.defaultID(ctx, owner)
	if err != nil {
		return Account{}, err
	}
	a.IsDefault = def == a.ID
	return a, nil
}

func (s *impl) ListAccounts(ctx context.Context, owner string) ([]Account, error) {
	items, err := s.b.Query(ctx, ownerPK(owner), "")
	if err != nil {
		return nil, err
	}
	var accts []Account
	var def string
	for _, it := range items {
		switch {
		case strings.HasPrefix(it.SK, "ACCT#"):
			a, err := decode[Account](it)
			if err != nil {
				return nil, err
			}
			accts = append(accts, a)
		case it.SK == defaultSK:
			p, err := decode[pointer](it)
			if err != nil {
				return nil, err
			}
			def = p.AccountID
		}
	}
	for i := range accts {
		accts[i].IsDefault = accts[i].ID == def
	}
	sort.Slice(accts, func(i, j int) bool {
		if !accts[i].Created.Equal(accts[j].Created) {
			return accts[i].Created.Before(accts[j].Created)
		}
		return accts[i].ID < accts[j].ID
	})
	return accts, nil
}

func (s *impl) FindAccountByAddress(ctx context.Context, owner, address string) (Account, error) {
	items, err := s.b.QueryIndex(ctx, addrKey(owner, address))
	if err != nil {
		return Account{}, err
	}
	for _, it := range items {
		if it.PK != ownerPK(owner) {
			continue
		}
		a, err := decode[Account](it)
		if err != nil {
			return Account{}, err
		}
		def, err := s.defaultID(ctx, owner)
		if err != nil {
			return Account{}, err
		}
		a.IsDefault = def == a.ID
		return a, nil
	}
	return Account{}, ErrNotFound
}

func (s *impl) SetDefaultAccount(ctx context.Context, owner, id string) error {
	if _, _, err := load[Account](ctx, s.b, ownerPK(owner), acctSK(id)); err != nil {
		return err
	}
	return s.b.Transact(ctx, []Op{{Kind: OpPut, Item: Item{PK: ownerPK(owner), SK: defaultSK, Data: encode(pointer{id})}}})
}

// logoPK keeps logos out of the owner's partition, which ListAccounts reads whole.
func logoPK(owner, id string) string { return "LOGO#" + owner + "#" + id }

const logoSK = "META"

type logoRow struct {
	ID  string `json:"id"`
	PNG []byte `json:"png"`
}

func (s *impl) SetAccountLogo(ctx context.Context, owner, id string, png []byte) error {
	row := logoRow{PNG: png}
	op := Op{Kind: OpDelete, Item: Item{PK: logoPK(owner, id), SK: logoSK}}
	if len(png) > 0 {
		row.ID = strings.ToLower(rand.Text())
		op = Op{Kind: OpPut, Item: Item{PK: logoPK(owner, id), SK: logoSK, Data: encode(row)}}
	}
	_, err := modifyWith(ctx, s.b, ownerPK(owner), acctSK(id), func(a *Account) error {
		if row.ID != "" && a.Status == StatusDisconnected {
			return ErrInvalidTransition
		}
		a.LogoID = row.ID
		a.Updated = s.now().UTC()
		return nil
	}, func(Account) []Op { return []Op{op} })
	return err
}

func (s *impl) AccountLogo(ctx context.Context, owner, id, logoID string) ([]byte, error) {
	row, _, err := load[logoRow](ctx, s.b, logoPK(owner, id), logoSK)
	if err != nil {
		return nil, err
	}
	if row.ID != logoID {
		return nil, ErrNotFound
	}
	return row.PNG, nil
}

// LogoSHA256 is the hex SHA-256 of a's logo picture, empty when it has none or
// the picture cannot be read. logo.Normalize redraws every upload the same way,
// so the same file uploaded twice, or the served PNG uploaded again, has one
// digest under two ids. A re-encoded or resized copy has another.
func LogoSHA256(ctx context.Context, st Store, a Account) string {
	if a.LogoID == "" {
		return ""
	}
	png, err := st.AccountLogo(ctx, a.Owner, a.ID, a.LogoID)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(png)
	return hex.EncodeToString(sum[:])
}

// SiblingLogoSHA256 is o's LogoSHA256 when self has a logo, the one case in
// which o's picture is compared with self's, and empty without a read otherwise.
func SiblingLogoSHA256(ctx context.Context, st Store, self, o Account) string {
	if self.LogoID == "" {
		return ""
	}
	return LogoSHA256(ctx, st, o)
}

func (s *impl) DisconnectAccount(ctx context.Context, owner, id string, now time.Time) error {
	_, err := modifyWith(ctx, s.b, ownerPK(owner), acctSK(id), func(a *Account) error {
		a.RefreshToken = nil
		a.Version++ // a write-back that read the old credential must not land
		a.SendEnabled = false
		a.InviteEnabled = false
		a.Status = StatusDisconnected
		a.LastError = ""
		a.LogoID = ""
		a.Updated = now.UTC()
		return nil
	}, func(Account) []Op {
		// Unconditional, so a logo row no account names goes too.
		return []Op{{Kind: OpDelete, Item: Item{PK: logoPK(owner, id), SK: logoSK}}}
	})
	return err
}

// ---- OAuth clients, codes, sessions, refresh families ----

func (s *impl) CreateOAuthClient(ctx context.Context, c OAuthClient) error {
	err := s.b.Transact(ctx, []Op{{Kind: OpPut, Cond: Cond{Kind: CondAbsent},
		Item: Item{PK: "CLIENT#" + c.ID, SK: "META", Data: encode(c)}}})
	if _, failed := condIndex(err); failed {
		return ErrConflict
	}
	return err
}

func (s *impl) GetOAuthClient(ctx context.Context, id string) (OAuthClient, error) {
	c, _, err := load[OAuthClient](ctx, s.b, "CLIENT#"+id, "META")
	return c, err
}

func (s *impl) CreateAuthCode(ctx context.Context, c AuthCode) error {
	err := s.b.Transact(ctx, []Op{{Kind: OpPut, Cond: Cond{Kind: CondAbsent}, Item: Item{
		PK: "CODE#" + c.Hash, SK: "META", Data: encode(c), TTL: secs(c.Expires.Add(AuthCodeRetention))}}})
	if _, failed := condIndex(err); failed {
		return ErrConflict
	}
	return err
}

func (s *impl) RedeemAuthCode(ctx context.Context, hash string, now time.Time) (AuthCode, error) {
	return modify(ctx, s.b, "CODE#"+hash, "META", func(c *AuthCode) error {
		if c.RedeemedAt != nil {
			return ErrAlreadyRedeemed
		}
		if now.After(c.Expires) {
			return ErrExpired
		}
		t := now.UTC()
		c.RedeemedAt = &t
		return nil
	})
}

func famSessionSK(hash string) string { return "SESS#" + hash }

func (s *impl) CreateSession(ctx context.Context, sess Session) error {
	ops := []Op{{Kind: OpPut, Cond: Cond{Kind: CondAbsent}, Item: Item{
		PK: "SESS#" + sess.Hash, SK: "META", Data: encode(sess), TTL: secs(sess.Expires)}}}
	if sess.FamilyID != "" {
		ops = append(ops, Op{Kind: OpPut, Item: Item{
			PK: "FAM#" + sess.FamilyID, SK: famSessionSK(sess.Hash), Data: []byte("{}"), TTL: secs(sess.Expires)}})
	}
	err := s.b.Transact(ctx, ops)
	if _, failed := condIndex(err); failed {
		return ErrConflict
	}
	return err
}

func (s *impl) GetSession(ctx context.Context, hash string) (Session, error) {
	v, _, err := load[Session](ctx, s.b, "SESS#"+hash, "META")
	return v, err
}

func (s *impl) RevokeSession(ctx context.Context, hash string) error {
	_, err := modify(ctx, s.b, "SESS#"+hash, "META", func(v *Session) error {
		if v.Revoked {
			return errSkip
		}
		v.Revoked = true
		return nil
	})
	return err
}

// WorkspaceRevocationKey is where the revocation row of workspace session sid
// lives. moose-approver reads the row at this key straight from the moose-email
// table, so both sides must agree on it.
func WorkspaceRevocationKey(sid string) (pk, sk string) { return "WSREV#" + sid, "META" }

func wsRevPK(sid string) string { pk, _ := WorkspaceRevocationKey(sid); return pk }

func (s *impl) RevokeWorkspaceSession(ctx context.Context, sid string, until time.Time) error {
	if sid == "" {
		return errors.New("emailstore: empty workspace session id")
	}
	return s.b.Transact(ctx, []Op{{Kind: OpPut, Item: Item{
		PK: wsRevPK(sid), SK: "META", Data: []byte("{}"), TTL: secs(until)}}})
}

func (s *impl) WorkspaceSessionRevoked(ctx context.Context, sid string) (bool, error) {
	if sid == "" {
		return false, errors.New("emailstore: empty workspace session id")
	}
	_, ok, err := s.b.Get(ctx, wsRevPK(sid), "META")
	return ok, err
}

func (s *impl) CreateRefreshFamily(ctx context.Context, f RefreshFamily) error {
	err := s.b.Transact(ctx, []Op{{Kind: OpPut, Cond: Cond{Kind: CondAbsent}, Item: Item{
		PK: "FAM#" + f.ID, SK: "META", Data: encode(f), TTL: secs(f.AbsExpires.Add(24 * time.Hour))}}})
	if _, failed := condIndex(err); failed {
		return ErrConflict
	}
	return err
}

func (s *impl) GetRefreshFamily(ctx context.Context, id string) (RefreshFamily, error) {
	f, _, err := load[RefreshFamily](ctx, s.b, "FAM#"+id, "META")
	return f, err
}

func (s *impl) RotateRefresh(ctx context.Context, familyID, presentedHash, newHash string, now time.Time) (RotateOutcome, error) {
	return s.RotateRefreshWithPair(ctx, familyID, presentedHash, newHash, nil, now)
}

func (s *impl) RotateRefreshWithPair(ctx context.Context, familyID, presentedHash, newHash string, pair []byte, now time.Time) (RotateOutcome, error) {
	if presentedHash == "" || newHash == "" {
		return "", ErrNotFound
	}
	var out RotateOutcome
	_, err := modify(ctx, s.b, "FAM#"+familyID, "META", func(f *RefreshFamily) error {
		out = rotate(f, presentedHash, newHash, pair, now.UTC())
		if out == OutcomeRevoked || out == OutcomeExpired {
			return errSkip
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if out == OutcomeReused {
		if err := s.revokeSessions(ctx, familyID); err != nil {
			return out, err
		}
	}
	return out, nil
}

// rotate decides and applies one refresh presentation to f in memory.
func rotate(f *RefreshFamily, presented, newHash string, pair []byte, now time.Time) RotateOutcome {
	switch {
	case f.Revoked:
		return OutcomeRevoked
	case now.After(f.IdleExpires) || now.After(f.AbsExpires):
		return OutcomeExpired
	case presented == f.CurrentHash:
		until := now.Add(RefreshGrace)
		f.PrevHash, f.PrevUntil, f.GraceUsed = f.CurrentHash, &until, false
		f.CurrentHash, f.GracePair = newHash, pair
		f.LastRotated = now
		f.IdleExpires = now.Add(RefreshIdleTTL)
		if f.IdleExpires.After(f.AbsExpires) {
			f.IdleExpires = f.AbsExpires
		}
		return OutcomeRotated
	case presented == f.PrevHash && f.PrevUntil != nil && !now.After(*f.PrevUntil) && !f.GraceUsed:
		f.GraceUsed = true
		return OutcomeGraceReplay
	default:
		f.Revoked, f.GracePair = true, nil
		return OutcomeReused
	}
}

func (s *impl) RevokeFamily(ctx context.Context, familyID string) error {
	if _, err := modify(ctx, s.b, "FAM#"+familyID, "META", func(f *RefreshFamily) error {
		if f.Revoked {
			return errSkip
		}
		f.Revoked = true
		return nil
	}); err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	return s.revokeSessions(ctx, familyID)
}

func (s *impl) revokeSessions(ctx context.Context, familyID string) error {
	idx, err := s.b.Query(ctx, "FAM#"+familyID, "SESS#")
	if err != nil {
		return err
	}
	for _, it := range idx {
		if err := s.RevokeSession(ctx, strings.TrimPrefix(it.SK, "SESS#")); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	return nil
}

// ---- connect states ----

func (s *impl) PutConnectState(ctx context.Context, c ConnectState) error {
	err := s.b.Transact(ctx, []Op{{Kind: OpPut, Cond: Cond{Kind: CondAbsent}, Item: Item{
		PK: "CSTATE#" + c.Hash, SK: "META", Data: encode(c), TTL: secs(c.Expires.Add(time.Hour))}}})
	if _, failed := condIndex(err); failed {
		return ErrConflict
	}
	return err
}

func (s *impl) TakeConnectState(ctx context.Context, hash string, now time.Time) (ConnectState, error) {
	c, it, err := load[ConnectState](ctx, s.b, "CSTATE#"+hash, "META")
	if err != nil {
		return ConnectState{}, err
	}
	err = s.b.Transact(ctx, []Op{{Kind: OpDelete, Item: it, Cond: Cond{Kind: CondVer, Ver: it.Ver}}})
	if _, failed := condIndex(err); failed {
		return ConnectState{}, ErrNotFound
	}
	if err != nil {
		return ConnectState{}, err
	}
	if now.After(c.Expires) {
		return ConnectState{}, ErrNotFound
	}
	return c, nil
}

// ---- authorize transactions ----

func (s *impl) PutAuthTxn(ctx context.Context, t AuthTxn) error {
	err := s.b.Transact(ctx, []Op{{Kind: OpPut, Cond: Cond{Kind: CondAbsent}, Item: Item{
		PK: "ATXN#" + t.Hash, SK: "META", Data: encode(t), TTL: secs(t.Expires.Add(time.Hour))}}})
	if _, failed := condIndex(err); failed {
		return ErrConflict
	}
	return err
}

func (s *impl) GetAuthTxn(ctx context.Context, hash string, now time.Time) (AuthTxn, error) {
	t, _, err := load[AuthTxn](ctx, s.b, "ATXN#"+hash, "META")
	if err != nil {
		return AuthTxn{}, err
	}
	if now.After(t.Expires) {
		return AuthTxn{}, ErrNotFound
	}
	return t, nil
}

func (s *impl) TakeAuthTxn(ctx context.Context, hash string, now time.Time) (AuthTxn, error) {
	t, it, err := load[AuthTxn](ctx, s.b, "ATXN#"+hash, "META")
	if err != nil {
		return AuthTxn{}, err
	}
	err = s.b.Transact(ctx, []Op{{Kind: OpDelete, Item: it, Cond: Cond{Kind: CondVer, Ver: it.Ver}}})
	if _, failed := condIndex(err); failed {
		return AuthTxn{}, ErrNotFound
	}
	if err != nil {
		return AuthTxn{}, err
	}
	if now.After(t.Expires) {
		return AuthTxn{}, ErrNotFound
	}
	return t, nil
}

// ---- approvals ----

func approvalPK(id string) string { return "APPR#" + id }
func idemPK(key string) string    { return "IDEM#" + key }

func (s *impl) CreateApproval(ctx context.Context, a Approval, now time.Time) (Approval, bool, error) {
	if a.ID == "" || a.IdempotencyKey == "" {
		return Approval{}, false, errors.New("emailstore: approval needs id and idempotency key")
	}
	if a.Status == "" {
		a.Status = ApprovalPending
	}
	if a.Created.IsZero() {
		a.Created = now.UTC()
	}
	ttl := secs(now.Add(ApprovalTTL))
	ops := []Op{
		{Kind: OpPut, Cond: Cond{Kind: CondAbsent}, Item: Item{PK: approvalPK(a.ID), SK: "META", G1: approvalIndex(a.Kind, a.AccountID), Data: encode(a), TTL: ttl}},
		{Kind: OpPut, Cond: Cond{Kind: CondAbsent}, Item: Item{PK: idemPK(a.IdempotencyKey), SK: "META", Data: encode(pointer{a.ID}), TTL: ttl}},
	}
	if SweptKind(a.Kind) {
		ops = append(ops, Op{Kind: OpPut, Cond: Cond{Kind: CondAbsent}, Item: Item{
			PK: approvalSweepPK(a.ID), SK: "META", G1: approvalSweepIndex, Data: encode(pointer{a.ID}), TTL: ttl}})
	}
	err := s.b.Transact(ctx, ops)
	if i, failed := condIndex(err); failed {
		if i != 1 {
			return Approval{}, false, ErrConflict
		}
		p, _, err := load[pointer](ctx, s.b, idemPK(a.IdempotencyKey), "META")
		if err != nil {
			return Approval{}, false, err
		}
		got, err := s.GetApproval(ctx, p.AccountID)
		return got, false, err
	}
	if err != nil {
		return Approval{}, false, err
	}
	a.TTL = ttl
	return a, true, nil
}

// SweptKind reports whether the sweeper applies approvals of kind without the
// agent: their create also writes a sweep marker row.
func SweptKind(kind string) bool {
	switch kind {
	case KindAccountInviteEnable, KindContactTrustBatch, KindEmailSend, KindEmailSendBatch, KindAccountSendEnable:
		return true
	}
	return false
}

// approvalSweepIndex is the secondary-index key of every sweep marker, so the
// sweeper lists open approvals of the swept kinds without a scan.
const approvalSweepIndex = "APPRSWEEP"

func approvalSweepPK(id string) string { return "APPRSWEEP#" + id }

func (s *impl) ListApprovalSweep(ctx context.Context) ([]string, error) {
	items, err := s.b.QueryIndex(ctx, approvalSweepIndex)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(items))
	for _, it := range items {
		if id, ok := strings.CutPrefix(it.PK, "APPRSWEEP#"); ok && it.SK == "META" {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids, nil
}

func (s *impl) DropApprovalSweep(ctx context.Context, id string) error {
	it, ok, err := s.b.Get(ctx, approvalSweepPK(id), "META")
	if err != nil || !ok {
		return err // absent: already dropped
	}
	err = s.b.Transact(ctx, []Op{{Kind: OpDelete, Cond: Cond{Kind: CondVer, Ver: it.Ver}, Item: Item{PK: it.PK, SK: it.SK}}})
	if _, failed := condIndex(err); failed {
		return nil // a concurrent drop won
	}
	return err
}

// approvalIndex is the secondary-index key that finds an account's approvals of
// one kind. Approvals without an account are not indexed.
func approvalIndex(kind, accountID string) string {
	if accountID == "" {
		return ""
	}
	return "APPRACCT#" + accountID + "#" + kind
}

func (s *impl) FindApprovals(ctx context.Context, kind, accountID string) ([]Approval, error) {
	if accountID == "" {
		return nil, nil
	}
	items, err := s.b.QueryIndex(ctx, approvalIndex(kind, accountID))
	if err != nil {
		return nil, err
	}
	out := make([]Approval, 0, len(items))
	for _, it := range items {
		if !strings.HasPrefix(it.PK, "APPR#") || it.SK != "META" {
			continue
		}
		a, err := decode[Approval](it)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Created.After(out[j].Created) })
	return out, nil
}

func (s *impl) FindApprovalByKey(ctx context.Context, key string) (Approval, error) {
	p, _, err := load[pointer](ctx, s.b, idemPK(key), "META")
	if err != nil {
		return Approval{}, err
	}
	return s.GetApproval(ctx, p.AccountID)
}

func (s *impl) GetApproval(ctx context.Context, id string) (Approval, error) {
	a, _, err := load[Approval](ctx, s.b, approvalPK(id), "META")
	return a, err
}

func (s *impl) TransitionApproval(ctx context.Context, id string, from []string, to string, clearSnapshot bool) (Approval, error) {
	return modify(ctx, s.b, approvalPK(id), "META", func(a *Approval) error {
		ok := false
		for _, f := range from {
			ok = ok || a.Status == f
		}
		if !ok {
			return fmt.Errorf("%w: %s -> %s", ErrInvalidTransition, a.Status, to)
		}
		a.Status = to
		if clearSnapshot {
			a.Snapshot = nil
		}
		return nil
	})
}

// ---- send ledger and hourly cap ----

func sendPK(requestID string) string { return "SEND#" + requestID }
func capPK(accountID string) string  { return "ACCT#" + accountID }
func capSK(t time.Time) string       { return "CAP#" + HourKey(t) }

// capOp returns the counter op for the hour containing t. The counter row
// outlives its hour by CapRetention.
func capOp(accountID string, t time.Time, delta, max int64) Op {
	hourEnd := t.UTC().Truncate(time.Hour).Add(time.Hour)
	return Op{Kind: OpIncr, Delta: delta, Max: max,
		Item: Item{PK: capPK(accountID), SK: capSK(t), TTL: secs(hourEnd.Add(CapRetention))}}
}

func (s *impl) ClaimSend(ctx context.Context, row SendRow, capLimit int) error {
	if row.RequestID == "" || row.AccountID == "" {
		return errors.New("emailstore: send row needs request id and account id")
	}
	if capLimit <= 0 {
		return ErrRateLimited
	}
	now := s.now().UTC()
	if row.Created.IsZero() {
		row.Created = now
	}
	row.State, row.Updated = SendClaimed, row.Created
	row.Hour = HourKey(row.Created)
	err := s.b.Transact(ctx, []Op{
		{Kind: OpPut, Cond: Cond{Kind: CondAbsent}, Item: Item{
			PK: sendPK(row.RequestID), SK: "META", Data: encode(row), TTL: secs(row.Created.Add(LedgerTTL))}},
		capOp(row.AccountID, row.Created, 1, int64(capLimit)),
	})
	if i, failed := condIndex(err); failed {
		if i == 0 {
			return ErrAlreadyClaimed
		}
		return ErrRateLimited
	}
	return err
}

func (s *impl) GetSend(ctx context.Context, requestID string) (SendRow, error) {
	r, _, err := load[SendRow](ctx, s.b, sendPK(requestID), "META")
	return r, err
}

func (s *impl) AdvanceSend(ctx context.Context, requestID, from, to, providerMessageID string, now time.Time) (SendRow, error) {
	return modifyIndexed(ctx, s.b, sendPK(requestID), "META", func(r *SendRow) error {
		if r.State != from {
			return fmt.Errorf("%w: ledger row is %s, not %s", ErrConflict, r.State, from)
		}
		r.State, r.Updated = to, now.UTC()
		r.Seq++
		markSent(r, from, now)
		if to == SendDispatching && r.DispatchStarted.IsZero() {
			r.DispatchStarted = now.UTC()
		}
		if providerMessageID != "" {
			r.ProviderMessageID = providerMessageID
		}
		return nil
	}, func(r SendRow) []Op { return sendOutbox(r, from) }, sendG1)
}

func (s *impl) LeaseSend(ctx context.Context, requestID, owner string, ttl time.Duration, now time.Time) (SendRow, error) {
	return modifyIndexed(ctx, s.b, sendPK(requestID), "META", func(r *SendRow) error {
		if r.State != SendClaimed {
			return fmt.Errorf("%w: ledger row is %s, not %s", ErrConflict, r.State, SendClaimed)
		}
		if r.LeaseOwner != "" && r.LeaseOwner != owner && now.Before(r.LeaseExpires) {
			return fmt.Errorf("%w: %s", ErrLeaseHeld, requestID)
		}
		r.LeaseOwner, r.LeaseExpires, r.Updated = owner, now.UTC().Add(ttl), now.UTC()
		return nil
	}, nil, sendG1)
}

// markSent records owed post-send work in the same write that moves a row
// to sent, so the work survives a crash right after the move.
func markSent(r *SendRow, from string, now time.Time) {
	if r.State == SendSent && from != SendSent {
		r.PostSendPending, r.SentAt = true, now.UTC()
	}
}

// sendG1 puts a row in the sweep index while the sweeper has work for it:
// a staging draft not yet finished with, or post-send work pending.
func sendG1(r SendRow) string {
	if (r.StagingID != "" && !r.SweepDone) || r.PostSendPending {
		return sendSweepIndex
	}
	return ""
}

func (s *impl) MarkPostSendDone(ctx context.Context, requestID string) error {
	_, err := modifyIndexed(ctx, s.b, sendPK(requestID), "META", func(r *SendRow) error {
		if !r.PostSendPending {
			return errSkip
		}
		r.PostSendPending = false
		return nil
	}, nil, sendG1)
	return err
}

func (s *impl) FailSend(ctx context.Context, requestID, from string, now time.Time) error {
	for range 10 {
		row, it, err := load[SendRow](ctx, s.b, sendPK(requestID), "META")
		if err != nil {
			return err
		}
		if row.State != from {
			return fmt.Errorf("%w: ledger row is %s, not %s", ErrConflict, row.State, from)
		}
		hour, err := time.Parse("2006010215", row.Hour)
		if err != nil {
			return fmt.Errorf("emailstore: ledger hour %q: %w", row.Hour, err)
		}
		row.State, row.Updated = SendFailed, now.UTC()
		row.Seq++
		next := it
		next.Data, next.Ver = encode(row), it.Ver+1
		err = s.b.Transact(ctx, append([]Op{
			{Kind: OpPut, Item: next, Cond: Cond{Kind: CondVer, Ver: it.Ver}},
			capOp(row.AccountID, hour, -1, 0),
		}, sendOutbox(row, from)...))
		if i, failed := condIndex(err); failed {
			if i == 0 {
				continue
			}
			return fmt.Errorf("%w: cap counter for %s was already empty", ErrConflict, row.Hour)
		}
		return err
	}
	return fmt.Errorf("%w: too much contention on send %s", ErrConflict, requestID)
}

func (s *impl) RecordSendTrust(ctx context.Context, requestID string, results []TrustResult, now time.Time) (SendRow, error) {
	if len(results) == 0 {
		return SendRow{}, errors.New("emailstore: no trust results to record")
	}
	return modifyWith(ctx, s.b, sendPK(requestID), "META", func(r *SendRow) error {
		if r.State != SendSent {
			return fmt.Errorf("%w: ledger row is %s, not %s", ErrConflict, r.State, SendSent)
		}
		if len(r.TrustResults) > 0 {
			return fmt.Errorf("%w: trust results already recorded", ErrConflict)
		}
		r.TrustResults, r.Updated = append([]TrustResult(nil), results...), now.UTC()
		r.Seq++
		return nil
	}, func(r SendRow) []Op {
		return []Op{outboxPut(OutboxRow{RequestID: r.RequestID, Seq: r.Seq, State: PushSent, Reason: r.State, Trust: r.TrustResults, Next: r.Updated, Created: r.Updated}, Cond{})}
	})
}

const sendSweepIndex = "SENDSWEEP"

func (s *impl) PatchSend(ctx context.Context, requestID, from, to string, patch SendPatch, now time.Time) (SendRow, error) {
	for range 10 {
		it, ok, err := s.b.Get(ctx, sendPK(requestID), "META")
		if err != nil {
			return SendRow{}, err
		}
		if !ok {
			return SendRow{}, ErrNotFound
		}
		r, err := decode[SendRow](it)
		if err != nil {
			return SendRow{}, err
		}
		if r.State != from {
			return r, fmt.Errorf("%w: ledger row is %s, not %s", ErrConflict, r.State, from)
		}
		r.State, r.Updated = to, now.UTC()
		if to != from {
			r.Seq++
		}
		markSent(&r, from, now)
		if patch.StagingID != "" {
			r.StagingID = patch.StagingID
		}
		if patch.StagingMessageID != "" {
			r.StagingMessageID = patch.StagingMessageID
		}
		if patch.SentID != "" {
			r.SentID = patch.SentID
		}
		if patch.ProviderMessageID != "" {
			r.ProviderMessageID = patch.ProviderMessageID
		}
		if !patch.SendIssuedAt.IsZero() {
			r.SendIssuedAt = patch.SendIssuedAt.UTC()
		}
		if patch.ReconcileAttempts > 0 {
			r.ReconcileAttempts, r.LastReconcile = patch.ReconcileAttempts, patch.LastReconcile.UTC()
		}
		if patch.SweepDone {
			r.SweepDone = true
		}
		next := it
		next.Data, next.Ver = encode(r), it.Ver+1
		next.G1 = sendG1(r)
		ops := []Op{{Kind: OpPut, Item: next, Cond: Cond{Kind: CondVer, Ver: it.Ver}}}
		if to != from {
			ops = append(ops, sendOutbox(r, from)...)
		}
		err = s.b.Transact(ctx, ops)
		if _, lost := condIndex(err); lost {
			continue
		}
		if err != nil {
			return SendRow{}, err
		}
		return decode[SendRow](next)
	}
	return SendRow{}, fmt.Errorf("%w: too much contention on send %s", ErrConflict, requestID)
}

func (s *impl) ListSendSweep(ctx context.Context) ([]SendRow, error) {
	items, err := s.b.QueryIndex(ctx, sendSweepIndex)
	if err != nil {
		return nil, err
	}
	out := make([]SendRow, 0, len(items))
	for _, it := range items {
		r, err := decode[SendRow](it)
		if err != nil {
			return nil, err
		}
		if sendG1(r) == "" {
			continue // the index may lag a patch
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Created.Equal(out[j].Created) {
			return out[i].Created.Before(out[j].Created)
		}
		return out[i].RequestID < out[j].RequestID
	})
	return out, nil
}

func (s *impl) ReserveCap(ctx context.Context, accountID string, t time.Time, limit int) error {
	if limit <= 0 {
		return ErrRateLimited
	}
	err := s.b.Transact(ctx, []Op{capOp(accountID, t, 1, int64(limit))})
	if _, failed := condIndex(err); failed {
		return ErrRateLimited
	}
	return err
}

func (s *impl) ReleaseCap(ctx context.Context, accountID string, t time.Time) error {
	err := s.b.Transact(ctx, []Op{capOp(accountID, t, -1, 0)})
	if _, failed := condIndex(err); failed {
		return nil // already empty; releasing twice is harmless
	}
	return err
}

func (s *impl) HourlyCount(ctx context.Context, accountID string, t time.Time) (int, error) {
	it, ok, err := s.b.Get(ctx, capPK(accountID), capSK(t))
	if err != nil || !ok {
		return 0, err
	}
	return int(it.N), nil
}

// ---- contacts ----

func contactSK(address string) string {
	return "CONTACT#" + strings.ToLower(strings.TrimSpace(address))
}

func (s *impl) PutContact(ctx context.Context, c Contact) error {
	c.Address = strings.ToLower(strings.TrimSpace(c.Address))
	if c.AccountID == "" || c.Address == "" {
		return errors.New("emailstore: contact needs account id and address")
	}
	switch c.Trust {
	case "":
		c.Trust = TrustNew
	case TrustNew, TrustKnown, TrustTrusted, TrustBlocked:
	default:
		return fmt.Errorf("emailstore: unknown trust %q", c.Trust)
	}
	if c.Updated.IsZero() {
		c.Updated = s.now().UTC()
	}
	// Every write moves the row's version, so a batch that read the contact
	// earlier notices that it changed.
	for range 10 {
		pk, sk := capPK(c.AccountID), contactSK(c.Address)
		it, ok, err := s.b.Get(ctx, pk, sk)
		if err != nil {
			return err
		}
		op := Op{Kind: OpPut, Cond: Cond{Kind: CondAbsent}, Item: Item{PK: pk, SK: sk, Data: encode(c), Ver: 1}}
		if ok {
			op.Cond, op.Item.Ver = Cond{Kind: CondVer, Ver: it.Ver}, it.Ver+1
		}
		err = s.b.Transact(ctx, []Op{op})
		if _, lost := condIndex(err); lost {
			continue
		}
		return err
	}
	return fmt.Errorf("%w: too much contention on contact %s", ErrConflict, c.Address)
}

func (s *impl) GetContact(ctx context.Context, accountID, address string) (Contact, error) {
	c, _, err := load[Contact](ctx, s.b, capPK(accountID), contactSK(address))
	return c, err
}

func (s *impl) ListContacts(ctx context.Context, accountID string, f ContactFilter) ([]Contact, error) {
	items, err := s.b.Query(ctx, capPK(accountID), "CONTACT#")
	if err != nil {
		return nil, err
	}
	var out []Contact
	for _, it := range items {
		c, err := decode[Contact](it)
		if err != nil {
			return nil, err
		}
		if f.Trust != "" && c.Trust != f.Trust {
			continue
		}
		if f.Tag != "" && !hasTag(c.Tags, f.Tag) {
			continue
		}
		out = append(out, c)
	}
	return out, nil
}

func cbatchPK(requestID string) string { return "CBATCH#" + requestID }

func (s *impl) GetContactBatch(ctx context.Context, requestID string) (ContactBatchRow, error) {
	r, _, err := load[ContactBatchRow](ctx, s.b, cbatchPK(requestID), "META")
	return r, err
}

// MaxTransactWrites is the most writes DynamoDB takes in one transaction.
const MaxTransactWrites = 100

func (s *impl) ApplyContactBatch(ctx context.Context, row ContactBatchRow, addresses []string) (ContactBatchRow, error) {
	if row.RequestID == "" || row.AccountID == "" {
		return ContactBatchRow{}, errors.New("emailstore: contact batch needs request id and account id")
	}
	seen := map[string]bool{}
	clean := func(in []string) []string {
		var out []string
		for _, a := range in {
			a = strings.ToLower(strings.TrimSpace(a))
			if a != "" && !seen[a] {
				seen[a] = true
				out = append(out, a)
			}
		}
		sort.Strings(out)
		return out
	}
	addrs := clean(addresses)
	known := clean(row.Known) // an address in both is a trust change only
	if len(addrs)+len(known) == 0 {
		return ContactBatchRow{}, errors.New("emailstore: a contact batch needs an address")
	}
	if len(addrs) > MaxContactBatch {
		return ContactBatchRow{}, fmt.Errorf("%w: at most %d trust changes", ErrBatchTooLarge, MaxContactBatch)
	}
	now := s.now().UTC()
	if row.Created.IsZero() {
		row.Created = now
	}
	// A contact changed between the read and the write fails that op's
	// condition, and the whole transaction with it. Read that contact again
	// (the others are cached) and retry.
	type read struct {
		it Item
		ok bool
	}
	cache := map[string]read{}
	get := func(addr string) (read, error) {
		if r, hit := cache[addr]; hit {
			return r, nil
		}
		it, ok, err := s.b.Get(ctx, capPK(row.AccountID), contactSK(addr))
		if err != nil {
			return read{}, err
		}
		cache[addr] = read{it, ok}
		return cache[addr], nil
	}
	for range 10 {
		row.Applied, row.Skipped = nil, nil
		ops := []Op{{}}        // slot 0 is the claim, filled in once the lists are known
		opAddr := []string{""} // the contact each op writes, to re-read on a lost race
		for _, addr := range addrs {
			r, err := get(addr)
			if err != nil {
				return ContactBatchRow{}, err
			}
			c, it, cond := Contact{AccountID: row.AccountID, Address: addr}, Item{}, Cond{Kind: CondAbsent}
			if r.ok {
				if c, err = decode[Contact](r.it); err != nil {
					return ContactBatchRow{}, err
				}
				it, cond = r.it, Cond{Kind: CondVer, Ver: r.it.Ver}
			}
			opAddr = append(opAddr, addr)
			if c.Trust == TrustBlocked {
				// The blocked row is left as it is, but guarded: a concurrent
				// change must not slip past the read.
				row.Skipped = append(row.Skipped, addr)
				ops = append(ops, Op{Kind: OpPut, Cond: cond, Item: it})
				continue
			}
			c.Trust, c.Updated = TrustTrusted, now
			next := it
			next.PK, next.SK, next.Data, next.Ver = capPK(row.AccountID), contactSK(addr), encode(c), it.Ver+1
			ops = append(ops, Op{Kind: OpPut, Cond: cond, Item: next})
			row.Applied = append(row.Applied, addr)
		}
		row.Known = nil
		for _, addr := range known {
			r, err := get(addr)
			if err != nil {
				return ContactBatchRow{}, err
			}
			if r.ok {
				continue // existing trust, whatever it is, stays
			}
			opAddr = append(opAddr, addr)
			c := Contact{AccountID: row.AccountID, Address: addr, Trust: TrustKnown, Updated: now}
			ops = append(ops, Op{Kind: OpPut, Cond: Cond{Kind: CondAbsent}, Item: Item{
				PK: capPK(row.AccountID), SK: contactSK(addr), Data: encode(c), Ver: 1}})
			row.Known = append(row.Known, addr)
		}
		if len(ops) > MaxTransactWrites {
			return ContactBatchRow{}, fmt.Errorf("%w: %d writes", ErrBatchTooLarge, len(ops))
		}
		ops[0] = Op{Kind: OpPut, Cond: Cond{Kind: CondAbsent}, Item: Item{
			PK: cbatchPK(row.RequestID), SK: "META", Data: encode(row), TTL: secs(row.Created.Add(LedgerTTL))}}
		err := s.b.Transact(ctx, ops)
		if i, failed := condIndex(err); failed {
			if i == 0 {
				return ContactBatchRow{}, ErrBatchApplied
			}
			delete(cache, opAddr[i]) // only the contact that moved is read again
			continue
		}
		if err != nil {
			return ContactBatchRow{}, err
		}
		row.TTL = secs(row.Created.Add(LedgerTTL))
		return row, nil
	}
	return ContactBatchRow{}, fmt.Errorf("%w: too much contention on the contacts of %s", ErrConflict, row.AccountID)
}

func hasTag(tags []string, tag string) bool {
	for _, t := range tags {
		if t == tag {
			return true
		}
	}
	return false
}

// ---- audit ----

const (
	dayLayout = "2006-01-02"
	// auditSKTime is fixed width so sort keys order by time.
	auditSKTime = "2006-01-02T15:04:05.000000000Z"
)

func auditPK(owner string, t time.Time) string {
	return "AUDIT#" + owner + "#" + t.UTC().Format(dayLayout)
}

func (s *impl) AppendAudit(ctx context.Context, e AuditEvent) error {
	return s.b.Transact(ctx, []Op{s.auditOp(&e)})
}

func (s *impl) auditOp(e *AuditEvent) Op {
	if e.At.IsZero() {
		e.At = s.now().UTC()
	}
	e.At = e.At.UTC()
	sk := e.At.Format(auditSKTime) + "#" + e.RequestID
	return Op{Kind: OpPut, Item: Item{
		PK: auditPK(e.Owner, e.At), SK: sk, Data: encode(*e), TTL: secs(e.At.Add(AuditTTL))}}
}

// AppendAuditOnce writes the event with a marker row keyed by key in one
// transaction; the marker's absence condition makes a repeat write nothing.
// The marker lives as long as the event it guards.
func (s *impl) AppendAuditOnce(ctx context.Context, e AuditEvent, key string) error {
	if key == "" {
		return errors.New("emailstore: audit once needs a key")
	}
	op := s.auditOp(&e)
	marker := Op{Kind: OpPut, Cond: Cond{Kind: CondAbsent}, Item: Item{
		PK: "AUDITONCE#" + e.Owner + "#" + key, SK: "META", Data: encode(map[string]string{"key": key}), TTL: op.Item.TTL}}
	err := s.b.Transact(ctx, []Op{marker, op})
	if _, failed := condIndex(err); failed {
		return ErrConflict
	}
	return err
}

func (s *impl) ListAudit(ctx context.Context, owner string, since time.Time, limit int) ([]AuditEvent, error) {
	if limit <= 0 {
		limit = 100
	}
	now := s.now().UTC()
	if floor := now.Add(-AuditTTL); since.Before(floor) {
		since = floor
	}
	var out []AuditEvent
	for day := now.Truncate(24 * time.Hour); !day.Before(since.UTC().Truncate(24 * time.Hour)); day = day.Add(-24 * time.Hour) {
		items, err := s.b.Query(ctx, auditPK(owner, day), "")
		if err != nil {
			return nil, err
		}
		for i := len(items) - 1; i >= 0; i-- { // newest first within the day
			e, err := decode[AuditEvent](items[i])
			if err != nil {
				return nil, err
			}
			if e.At.Before(since) {
				continue
			}
			out = append(out, e)
			if len(out) >= limit {
				return out, nil
			}
		}
	}
	return out, nil
}

// ---- draft notes ----

func draftSK(draftID string) string { return "DRAFT#" + draftID }

func (s *impl) PutDraftMeta(ctx context.Context, m DraftMeta) error {
	if m.AccountID == "" || m.DraftID == "" {
		return errors.New("emailstore: draft meta needs account id and draft id")
	}
	if m.Updated.IsZero() {
		m.Updated = s.now().UTC()
	}
	return s.b.Transact(ctx, []Op{{Kind: OpPut, Item: Item{
		PK: capPK(m.AccountID), SK: draftSK(m.DraftID), Data: encode(m), TTL: secs(m.Updated.Add(DraftMetaTTL))}}})
}

func (s *impl) GetDraftMeta(ctx context.Context, accountID, draftID string) (DraftMeta, error) {
	m, _, err := load[DraftMeta](ctx, s.b, capPK(accountID), draftSK(draftID))
	return m, err
}

// ---- settings ----

const (
	settingsPK = "SETTINGS"
	killSK     = "KILL"
)

func (s *impl) SetKillSwitch(ctx context.Context, on bool, reason string, now time.Time) error {
	st := KillState{On: on, Reason: reason, At: now.UTC()}
	return s.b.Transact(ctx, []Op{{Kind: OpPut, Item: Item{PK: settingsPK, SK: killSK, Data: encode(st)}}})
}

func providerKillSK(provider string) string { return killSK + "#" + provider }

func (s *impl) SetProviderKillSwitch(ctx context.Context, provider string, on bool, reason string, now time.Time) error {
	if provider == "" {
		return errors.New("emailstore: provider kill switch needs a provider")
	}
	st := KillState{On: on, Reason: reason, At: now.UTC()}
	return s.b.Transact(ctx, []Op{{Kind: OpPut, Item: Item{PK: settingsPK, SK: providerKillSK(provider), Data: encode(st)}}})
}

func (s *impl) ProviderKillSwitch(ctx context.Context, provider string) (KillState, error) {
	st, _, err := load[KillState](ctx, s.b, settingsPK, providerKillSK(provider))
	if errors.Is(err, ErrNotFound) {
		return KillState{}, nil
	}
	return st, err
}

func (s *impl) KillSwitch(ctx context.Context) (KillState, error) {
	st, _, err := load[KillState](ctx, s.b, settingsPK, killSK)
	if errors.Is(err, ErrNotFound) {
		return KillState{}, nil
	}
	return st, err
}
