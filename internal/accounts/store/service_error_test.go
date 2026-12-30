package store

import (
	"context"
	"reflect"
	"testing"
	"time"
)

// updates records the patches a helper writes. Any other call panics.
type updates struct {
	Store
	got []AccountPatch
}

func (u *updates) UpdateAccount(_ context.Context, _, _ string, p AccountPatch) error {
	u.got = append(u.got, p)
	return nil
}

func TestServiceErrorsNameOnlyWhatFailsOnAWorkingAccount(t *testing.T) {
	a := Account{Status: StatusOK, Services: map[string]ServiceGrant{ServiceMail: {}, ServiceCalendar: {LastError: FailAuth}}}
	if got := a.ServiceErrors(); !reflect.DeepEqual(got, map[string]string{ServiceCalendar: FailAuth}) {
		t.Errorf("errors = %v", got)
	}
	a.Status = StatusNeedsReauth
	if got := a.ServiceErrors(); got != nil {
		t.Errorf("errors = %v on an account that needs reconnecting as a whole", got)
	}
}

func TestServiceErrorIsWrittenOnlyWhenItChanges(t *testing.T) {
	ctx, u := context.Background(), &updates{}
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	fine := Account{Services: map[string]ServiceGrant{ServiceCalendar: {GrantedAt: at}}}
	failing := Account{Services: map[string]ServiceGrant{ServiceCalendar: {GrantedAt: at, LastError: FailAuth}}}

	ClearServiceFailing(ctx, u, fine, ServiceCalendar)
	MarkServiceFailing(ctx, u, failing, ServiceCalendar, FailAuth)
	MarkServiceFailing(ctx, nil, fine, ServiceCalendar, FailAuth)
	if len(u.got) != 0 {
		t.Fatalf("wrote %d times with nothing to change", len(u.got))
	}
	MarkServiceFailing(ctx, u, fine, ServiceCalendar, FailAuth)
	ClearServiceFailing(ctx, u, failing, ServiceCalendar)
	want := []ServiceErrorPatch{{ServiceCalendar, FailAuth, at}, {ServiceCalendar, "", at}}
	if len(u.got) != 2 || *u.got[0].ServiceError != want[0] || *u.got[1].ServiceError != want[1] {
		t.Fatalf("patches = %+v, want %+v", u.got, want)
	}
}
