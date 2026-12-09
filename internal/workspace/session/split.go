package session

import (
	"context"
	"time"
)

// Split checks revocation with Read and writes it through Write. moose-approver
// reads moose-email's revocation row from DynamoDB directly (one read, no
// extra request or Lambda) and still asks moose-email to write it.
type Split struct {
	Read  func(ctx context.Context, sid string) (bool, error)
	Write Revocations
}

func (s Split) Revoked(ctx context.Context, sid string) (bool, error) {
	if !ValidSID(sid) {
		return false, ErrInvalid
	}
	return s.Read(ctx, sid)
}

func (s Split) Revoke(ctx context.Context, sid string, until time.Time) error {
	return s.Write.Revoke(ctx, sid, until)
}
