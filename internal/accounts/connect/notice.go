package connect

import (
	"net/url"

	"github.com/change-fabric/moose/internal/accounts/store"
)

// NoticeParts is the outcome a redirect carries, in reading order. Title is what
// happened and stands alone. Account names the provider too, because two rows
// can share an address. Detail is what is not connected, or what to do next.
type NoticeParts struct {
	Title   string `json:"title"`
	Account string `json:"account"`
	Detail  string `json:"detail,omitempty"`
	// bad marks an outcome that still needs the owner.
	bad bool
}

// Bad reports an outcome that still needs the owner.
func (n *NoticeParts) Bad() bool { return n.bad }

func (n *NoticeParts) String() string {
	if n == nil {
		return ""
	}
	out := n.Title + ": " + n.Account + "."
	if n.Detail != "" {
		out += " " + n.Detail
	}
	return out
}

// notice reads the outcome from a redirect's query, or nil when it has none.
// calendarOn is whether this moose serves calendars at all.
func notice(q url.Values, accts []store.Account, reg *Registry, calendarOn bool) *NoticeParts {
	for _, key := range []string{"connected", "reconnected", "granted", "sendoff", "disconnected"} {
		a, ok := findByID(accts, q.Get(key))
		if !ok {
			continue
		}
		n := &NoticeParts{Account: providerLabel(reg, accountProvider(a)) + " · " + a.Address}
		switch key {
		case "sendoff":
			n.Title = "Sending turned off"
		case "disconnected":
			n.Title, n.Detail = "Account disconnected", "Its tokens were deleted."
			if q.Get("access") == googleKept {
				n.Title, n.bad = "Disconnected, but Google may still allow access", true
				n.Detail = "moose deleted its tokens. Google did not confirm that it removed moose's access. Remove it at myaccount.google.com/connections."
			}
		default:
			n.signedIn(key, a, q, calendarOn)
		}
		return n
	}
	return nil
}

// signedIn words a sign-in or a calendar grant that was saved. What works is
// read from the stored account; the query only adds what it cannot show.
func (n *NoticeParts) signedIn(key string, a store.Account, q url.Values, calendarOn bool) {
	verb := "connected"
	if key == "reconnected" {
		verb = "reconnected"
	}
	mail, cal := hasMail(a), calendarLine(a)
	if mail && !calendarOn {
		cal = "" // an old grant says nothing while calendar is off
	}
	switch {
	case cal == calendarNeedsReconnect:
		n.Title, n.bad = "Calendar not working yet", true
		n.Detail = "You signed in, but the calendar still refuses moose."
		if mail {
			n.Detail += " Mail is not affected."
		}
		n.Detail += " Reconnect to try again."
		return
	case cal == calendarPartly:
		n.Title, n.bad = "Calendar only partly connected", true
		if key != "granted" && mail {
			n.Title = "Mail " + verb + ", calendar only partly connected"
		}
		n.Detail = "Use Grant missing calendar access to finish."
		return
	case key == "granted":
		n.Title = "Calendar connected"
	case !mail:
		n.Title = "Calendar " + verb
		switch q.Get("nomail") {
		case noMailNoGmail:
			n.Detail = "You are all set. This account has no Gmail."
		case noMailDeclined:
			n.Detail = "You are all set. Mail is not connected. If this account uses Gmail and you want it here, connect again and allow mail."
		}
	case cal == calendarConnected:
		n.Title, n.Detail = "Mail and calendar "+verb, sendingSentence(a)
	case q.Get("nocal") == noCalendarLost:
		n.Title, n.bad = "Mail "+verb+", calendar no longer connected", true
		n.Detail = "This sign-in came back without calendar permission. Use Grant calendar to add it again."
	default:
		n.Title, n.Detail = "Mail "+verb, sendingSentence(a)
		if q.Get("nocal") == noCalendarGiven {
			n.Detail = "Calendar is not connected. Use Grant calendar to add it. " + n.Detail
		}
	}
	if q.Get("calendar") == calendarUnchecked {
		if n.Detail != "" {
			n.Detail += " "
		}
		n.Detail += "The calendar could not be checked just now."
	}
}

// sendingSentence states the account's real sending state.
func sendingSentence(a store.Account) string {
	if a.SendEnabled {
		return "Sending is on."
	}
	return "Sending is off. You can turn it on below and approve it on your phone."
}
