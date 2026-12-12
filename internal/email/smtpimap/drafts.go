package smtpimap

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/mail"
	"regexp"

	"github.com/emersion/go-imap/v2"

	"github.com/change-fabric/moose/internal/email/provider"
)

// A draft is one message in the Drafts mailbox carrying \Draft and the IMAP
// keyword $moose-d-<token>. The token is the draft id and never changes:
// UpdateDraft appends the new version with the same keyword and then removes
// the old UID, so the UID (which IMAP changes on every edit) never leaks into
// the id. No header is added to the message.

const draftKeywordPrefix = "$moose-d-"

var draftToken = regexp.MustCompile(`^[0-9a-f]{32}$`)

func newToken() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("smtpimap: draft token: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

func keyword(token string) imap.Flag { return imap.Flag(draftKeywordPrefix + token) }

// draftBox selects the Drafts mailbox read-write (creating it when create is
// set and the server has none) and checks the server keeps custom keywords.
func (s *session) draftBox(create bool) (name string, sd *imap.SelectData, err error) {
	if create {
		name, err = s.ensure(provider.MailboxDraft, "Drafts")
	} else {
		name, err = s.resolve(provider.MailboxDraft)
	}
	if err != nil {
		return "", nil, err
	}
	sd, err = s.selectBox(name, false)
	if err != nil {
		return "", nil, err
	}
	if !hasFlag(sd.PermanentFlags, imap.FlagWildcard) {
		return "", nil, fmt.Errorf("%w: this server does not keep custom IMAP keywords on the Drafts mailbox, which drafts need", provider.ErrUnsupported)
	}
	return name, sd, nil
}

// retiredBox is where a server without UIDPLUS parks replaced drafts. It is
// moose's own folder, so it can be expunged whole.
const retiredBox = "Moose/Retired"

type removal int

const (
	removeByUIDExpunge removal = iota // UIDPLUS: UID EXPUNGE of exactly our UIDs
	removeByMove                      // MOVE into retiredBox, then EXPUNGE that folder only
)

// removalPath picks how drafts leave the Drafts mailbox. Plain EXPUNGE in
// Drafts is never used: it would also purge another client's \Deleted drafts.
func (s *session) removalPath() (removal, error) {
	caps := s.c.Caps()
	switch {
	case caps.Has(imap.CapUIDPlus) || caps.Has(imap.CapIMAP4rev2):
		return removeByUIDExpunge, nil
	case caps.Has(imap.CapMove):
		return removeByMove, nil
	}
	return 0, fmt.Errorf("%w: this server has neither UIDPLUS nor MOVE, so a draft cannot be replaced without expunging other clients' deleted messages", provider.ErrUnsupported)
}

// findDraft returns the UIDs of the draft's messages, newest last.
func (s *session) findDraft(token string) ([]imap.UID, error) {
	data, err := s.c.UIDSearch(&imap.SearchCriteria{Flag: []imap.Flag{keyword(token)}}, nil).Wait()
	if err != nil {
		return nil, s.err(err)
	}
	uids := data.AllUIDs()
	if len(uids) == 0 {
		return nil, fmt.Errorf("%w: draft", provider.ErrNotFound)
	}
	for i := range uids { // a failed update can leave two; keep them ordered
		for j := i + 1; j < len(uids); j++ {
			if uids[j] < uids[i] {
				uids[i], uids[j] = uids[j], uids[i]
			}
		}
	}
	return uids, nil
}

// removeUIDs takes the UIDs out of the selected Drafts mailbox by the path.
func (s *session) removeUIDs(how removal, uids []imap.UID) error {
	var set imap.UIDSet
	set.AddNum(uids...)
	if how == removeByMove {
		return s.retire(set)
	}
	if err := s.c.Store(set, &imap.StoreFlags{Op: imap.StoreFlagsAdd, Silent: true, Flags: []imap.Flag{imap.FlagDeleted}}, nil).Close(); err != nil {
		return s.err(err)
	}
	if err := s.c.UIDExpunge(set).Close(); err != nil {
		return s.err(err)
	}
	return nil
}

// retire UID MOVEs set out of the selected mailbox into retiredBox (created on
// first use), then flags everything in that folder \Deleted and expunges it.
// Only retiredBox is expunged.
func (s *session) retire(set imap.UIDSet) error {
	if _, err := s.resolve(retiredBox); err != nil {
		if !errors.Is(err, provider.ErrNotFound) {
			return err
		}
		if err := s.c.Create(retiredBox, nil).Wait(); err != nil {
			return s.err(err)
		}
		s.boxes = append(s.boxes, mailboxInfo{name: retiredBox})
	}
	if _, err := s.c.Move(set, retiredBox).Wait(); err != nil {
		return s.err(err)
	}
	if _, err := s.selectBox(retiredBox, false); err != nil {
		return err
	}
	var all imap.UIDSet
	all.AddRange(1, 0)
	if err := s.c.Store(all, &imap.StoreFlags{Op: imap.StoreFlagsAdd, Silent: true, Flags: []imap.Flag{imap.FlagDeleted}}, nil).Close(); err != nil {
		return s.err(err)
	}
	if err := s.c.Expunge().Close(); err != nil {
		return s.err(err)
	}
	return nil
}

func checkDraftRaw(raw []byte) error {
	if len(raw) > provider.MaxDraftRaw {
		return fmt.Errorf("%w: %d bytes", provider.ErrDraftTooLarge, len(raw))
	}
	return nil
}

// CreateDraft stores raw in Drafts and returns the keyword token as its id.
func (p *Provider) CreateDraft(ctx context.Context, in provider.DraftInput) (provider.Draft, error) {
	s, err := p.open(ctx)
	if err != nil {
		return provider.Draft{}, err
	}
	defer s.close()
	if err := checkDraftRaw(in.Raw); err != nil {
		return provider.Draft{}, err
	}
	token, err := newToken()
	if err != nil {
		return provider.Draft{}, err
	}
	return s.storeDraft(token, in.Raw, nil)
}

// storeDraft appends the draft. Without APPENDUID (no UIDPLUS) the new UID is
// the highest one carrying the keyword that is not in replacing.
func (s *session) storeDraft(token string, raw []byte, replacing []imap.UID) (provider.Draft, error) {
	name, sd, err := s.draftBox(true)
	if err != nil {
		return provider.Draft{}, err
	}
	data, err := s.appendRaw(name, raw, []imap.Flag{imap.FlagDraft, keyword(token)})
	if err != nil {
		return provider.Draft{}, err
	}
	uid := data.UID
	if uid == 0 {
		found, err := s.findDraft(token)
		if err != nil {
			return provider.Draft{}, err
		}
		for _, u := range found {
			if u > uid && !containsUID(replacing, u) {
				uid = u
			}
		}
		if uid == 0 {
			return provider.Draft{}, fmt.Errorf("%w: draft just appended", provider.ErrNotFound)
		}
	}
	d := provider.Draft{ID: token, MessageID: messageID(name, sd.UIDValidity, uid)}
	if m, err := mail.ReadMessage(bytes.NewReader(raw)); err == nil {
		d.ThreadID = threadIDFromHeader(m.Header)
	}
	return d, nil
}

func containsUID(list []imap.UID, u imap.UID) bool {
	for _, v := range list {
		if v == u {
			return true
		}
	}
	return false
}

// UpdateDraft replaces the draft's message and keeps its id.
func (p *Provider) UpdateDraft(ctx context.Context, id string, in provider.DraftInput) (provider.Draft, error) {
	s, err := p.open(ctx)
	if err != nil {
		return provider.Draft{}, err
	}
	defer s.close()
	if !draftToken.MatchString(id) {
		return provider.Draft{}, fmt.Errorf("%w: draft %q", provider.ErrNotFound, id)
	}
	if err := checkDraftRaw(in.Raw); err != nil {
		return provider.Draft{}, err
	}
	how, err := s.removalPath()
	if err != nil {
		return provider.Draft{}, err
	}
	if _, _, err := s.draftBox(false); err != nil {
		return provider.Draft{}, err
	}
	old, err := s.findDraft(id)
	if err != nil {
		return provider.Draft{}, err
	}
	d, err := s.storeDraft(id, in.Raw, old)
	if err != nil {
		return provider.Draft{}, err
	}
	if err := s.removeUIDs(how, old); err != nil {
		return provider.Draft{}, err
	}
	return d, nil
}

// GetDraftRaw returns the stored bytes. The size is checked before the body is read.
func (p *Provider) GetDraftRaw(ctx context.Context, id string) ([]byte, error) {
	s, err := p.open(ctx)
	if err != nil {
		return nil, err
	}
	defer s.close()
	if !draftToken.MatchString(id) {
		return nil, fmt.Errorf("%w: draft %q", provider.ErrNotFound, id)
	}
	if _, _, err := s.draftBox(false); err != nil {
		return nil, err
	}
	uids, err := s.findDraft(id)
	if err != nil {
		return nil, err
	}
	var set imap.UIDSet
	set.AddNum(uids[len(uids)-1])
	sizes, err := s.c.Fetch(set, &imap.FetchOptions{UID: true, RFC822Size: true}).Collect()
	if err != nil {
		return nil, s.err(err)
	}
	if len(sizes) == 0 {
		return nil, fmt.Errorf("%w: draft", provider.ErrNotFound)
	}
	if sizes[0].RFC822Size > provider.MaxDraftRaw {
		return nil, fmt.Errorf("%w: %d bytes", provider.ErrDraftTooLarge, sizes[0].RFC822Size)
	}
	got, err := s.c.Fetch(set, &imap.FetchOptions{UID: true, BodySection: []*imap.FetchItemBodySection{{Peek: true}}}).Collect()
	if err != nil {
		return nil, s.err(err)
	}
	if len(got) == 0 || len(got[0].BodySection) == 0 {
		return nil, fmt.Errorf("%w: draft", provider.ErrNotFound)
	}
	return got[0].BodySection[0].Bytes, nil
}

// DeleteDraft removes the draft's message.
func (p *Provider) DeleteDraft(ctx context.Context, id string) error {
	s, err := p.open(ctx)
	if err != nil {
		return err
	}
	defer s.close()
	if !draftToken.MatchString(id) {
		return fmt.Errorf("%w: draft %q", provider.ErrNotFound, id)
	}
	how, err := s.removalPath()
	if err != nil {
		return err
	}
	if _, _, err := s.draftBox(false); err != nil {
		return err
	}
	uids, err := s.findDraft(id)
	if err != nil {
		return err
	}
	return s.removeUIDs(how, uids)
}
