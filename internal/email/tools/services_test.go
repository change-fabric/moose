package tools_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/accounts/store"
	"github.com/change-fabric/moose/internal/email/tools"
)

// calendarOnly adds a Google account that granted calendar and no mail, at addr.
func (e *env) calendarOnly(id, addr string) {
	e.t.Helper()
	e.n++
	a := store.Account{
		Owner: "pat", ID: id, Provider: store.ProviderGoogle, ProviderUID: "uid-" + id, Address: addr, Nickname: fmt.Sprintf("n%d", e.n),
		ColorIndex: e.n, Status: store.StatusOK, HourlyCap: 10, Created: now.Add(time.Duration(e.n) * time.Second), Updated: now,
		Services: map[string]store.ServiceGrant{store.ServiceCalendar: {Scopes: []string{"calendar.events"}, GrantedAt: now}},
	}
	if err := e.st.CreateAccount(context.Background(), a); err != nil {
		e.t.Fatal(err)
	}
}

func TestMailToolsSkipCalendarOnly(t *testing.T) {
	e := newEnv(t)
	e.account("acc_mail", "pat@x.com", store.StatusOK)
	e.calendarOnly("acc_cal", "pat@x.com")
	var out tools.ListAccountsOut
	if res := e.call(tools.ToolListAccounts, nil, &out); res.IsError {
		t.Fatal(errText(res))
	}
	if len(out.Accounts) != 1 || out.Accounts[0].AccountID != "acc_mail" {
		t.Fatalf("accounts = %+v", out.Accounts)
	}
	if got := strings.Join(out.Accounts[0].Services, ","); got != "mail" {
		t.Errorf("services = %q", got)
	}
}

func TestMailNotAvailable(t *testing.T) {
	e := newEnv(t)
	e.account("acc_mail", "pat@x.com", store.StatusOK)
	e.calendarOnly("acc_cal", "cal@x.com")
	for _, tool := range []string{tools.ToolListAccounts} {
		res := e.call(tool, map[string]any{"account": "acc_cal"}, nil)
		if !res.IsError || !strings.HasPrefix(errText(res), "mail_not_available:") {
			t.Errorf("%s: %q", tool, errText(res))
		}
	}
	res := e.call(tools.ToolCreateDraft, map[string]any{"account_id": "cal@x.com", "from_address": "cal@x.com", "to": []string{"a@x.com"}}, nil)
	if !res.IsError || !strings.HasPrefix(errText(res), "mail_not_available:") {
		t.Errorf("create draft: %q", errText(res))
	}
}

// TestMailNotAvailableNamesFailingRef holds that a request naming a mail
// account first and a calendar-only account second reports the calendar-only
// account, not the first account the full reference list resolves to.
func TestMailNotAvailableNamesFailingRef(t *testing.T) {
	e := newEnv(t)
	e.account("acc_mail", "pat@x.com", store.StatusOK)
	e.calendarOnly("acc_cal", "cal@x.com")
	res := e.call(tools.ToolListAccounts, map[string]any{"account": []string{"acc_mail", "acc_cal"}}, nil)
	msg := errText(res)
	if !res.IsError || !strings.HasPrefix(msg, "mail_not_available:") {
		t.Fatalf("got %q", msg)
	}
	if !strings.Contains(msg, "acc_cal") || strings.Contains(msg, "acc_mail") {
		t.Errorf("error names the wrong account: %s", msg)
	}
}

func TestAmbiguousRefListsCandidates(t *testing.T) {
	e := newEnv(t)
	e.account("acc_mail", "pat@x.com", store.StatusOK)
	e.calendarOnly("acc_cal", "pat@x.com")
	res := e.call(tools.ToolCreateDraft, map[string]any{"account_id": "pat@x.com", "from_address": "pat@x.com", "to": []string{"a@x.com"}}, nil)
	msg := errText(res)
	if !res.IsError || !strings.HasPrefix(msg, "ambiguous_account:") {
		t.Fatalf("got %q", msg)
	}
	for _, want := range []string{"acc_mail", "acc_cal", "google", "services: mail", "services: calendar"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error lacks %q: %s", want, msg)
		}
	}
}
