package store

import (
	"context"
	"reflect"
	"testing"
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
	fine := Account{Version: 3, Services: map[string]ServiceGrant{ServiceCalendar: {}}}
	failing := Account{Version: 3, Services: map[string]ServiceGrant{ServiceCalendar: {LastError: FailAuth}}}

	ClearServiceFailing(ctx, u, fine, ServiceCalendar)
	MarkServiceFailing(ctx, u, failing, ServiceCalendar, FailAuth)
	MarkServiceFailing(ctx, nil, fine, ServiceCalendar, FailAuth)
	if len(u.got) != 0 {
		t.Fatalf("wrote %d times with nothing to change", len(u.got))
	}
	MarkServiceFailing(ctx, u, fine, ServiceCalendar, FailAuth)
	ClearServiceFailing(ctx, u, failing, ServiceCalendar)
	want := []ServiceErrorPatch{{ServiceCalendar, FailAuth, 3}, {ServiceCalendar, "", 3}}
	if len(u.got) != 2 || *u.got[0].ServiceError != want[0] || *u.got[1].ServiceError != want[1] {
		t.Fatalf("patches = %+v, want %+v", u.got, want)
	}
}
