//go:build spike

package main

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
)

func probeMSAAddress(s *spike) (string, string) {
	g := s.call("GET", q("/me", "$select", "mail,userPrincipalName"), nil)
	if !g.ok() {
		return statusFail, "GET /me: " + g.summary()
	}
	mail, upn := gs(g.JSON, "mail"), gs(g.JSON, "userPrincipalName")
	tid, oid := gs(s.firstClaims, "tid"), gs(s.firstClaims, "oid")
	s.note("mail_null", mail == "")
	s.note("upn_present", upn != "")
	s.note("mail_equals_upn", strings.EqualFold(mail, upn))
	s.note("id_token_tid", tid) // tenant id, not personal data; the MSA tenant is a public constant
	s.note("id_token_tid_is_msa_tenant", tid == msaTenant)
	s.note("id_token_oid_present", oid != "")
	s.note("id_token_claim_names", sortStrings(keys(s.firstClaims)))
	addrOK := mail != "" || upn != ""
	return verdict(addrOK && tid != "" && oid != ""), fmt.Sprintf(
		"mail null=%v, upn present=%v, mail==upn=%v; id_token tid present=%v (msa tenant=%v), oid present=%v",
		mail == "", upn != "", strings.EqualFold(mail, upn), tid != "", tid == msaTenant, oid != "")
}

func probeIDTokenRead(s *spike) (string, string) {
	c := s.firstClaims
	if c == nil {
		return statusFail, "id_token missing or not decodable"
	}
	aud, iss, ver := gs(c, "aud"), gs(c, "iss"), gs(c, "ver")
	s.note("aud_is_client_id", aud == clientID)
	s.note("iss", iss)
	s.note("ver", ver)
	s.note("claim_names", sortStrings(keys(c)))
	return verdict(aud == clientID), fmt.Sprintf("aud==client_id %v, ver %s, iss %s", aud == clientID, ver, iss)
}

func probeScopeReport(s *spike) (string, string) {
	granted := strings.Fields(s.tok.scope)
	s.note("token_answer", s.tok.safe)
	s.note("granted_scope_tokens", granted)
	prefixed := 0
	have := map[string]bool{}
	for _, g := range granted {
		if strings.HasPrefix(strings.ToLower(g), "https://graph.microsoft.com/") {
			prefixed++
		}
		have[strings.ToLower(g[strings.LastIndex(g, "/")+1:])] = true
	}
	var missing []string
	for _, w := range []string{"User.Read", "Mail.ReadWrite", "Mail.Send", "Calendars.ReadWrite"} {
		if !have[strings.ToLower(w)] {
			missing = append(missing, w)
		}
	}
	s.note("missing_after_normalising", missing)
	return verdict(len(missing) == 0), fmt.Sprintf("scope=%q; %d of %d tokens carry the Graph prefix; missing after normalising: %v",
		s.tok.scope, prefixed, len(granted), missing)
}

func probeSharedScope(s *spike) (string, string) {
	scopes := append(slices.Clone(baseScopes), "Calendars.Read.Shared")
	t, te, err := refreshGrant(s.ctx, s.hc, s.tok.refresh, scopes)
	if err != nil {
		return statusInfo, "transport: " + err.Error()
	}
	if te != nil {
		s.note("token_error", te)
		return statusInfo, fmt.Sprintf("Calendars.Read.Shared refused: %s (codes %v)", te.Code, te.ErrorCodes)
	}
	// Do not adopt this token set; the run keeps the original grant.
	s.note("token_answer", t.safe)
	has := strings.Contains(strings.ToLower(t.scope), "calendars.read.shared")
	return statusInfo, fmt.Sprintf("refresh asking for Calendars.Read.Shared answered 200; scope contains it=%v; scope=%q", has, t.scope)
}

func probeCalendar403(s *spike) (string, string) {
	mailOnly := []string{"openid", "profile", "offline_access", "User.Read", "Mail.ReadWrite"}
	t, te, err := refreshGrant(s.ctx, s.hc, s.tok.refresh, mailOnly)
	if err != nil {
		return statusInfo, "transport: " + err.Error()
	}
	if te != nil {
		s.note("token_error", te)
		return statusInfo, "could not mint a mail-only token: " + te.Error()
	}
	s.note("narrow_token_answer", t.safe)
	g := s.call("GET", q("/me/calendar/calendarView",
		"startDateTime", "2027-01-01T00:00:00Z", "endDateTime", "2027-01-02T00:00:00Z", "$top", "1", "$select", "id"),
		nil, withToken(t.access))
	return verdict(g.Status == 403 && g.code() == "ErrorAccessDenied"),
		fmt.Sprintf("calendarView with a token scoped %q: %s", t.scope, g.summary())
}

// probeRefreshRotation refreshes twice and records whether the refresh token
// changes each time, by hash only. grant-identity rides along: the refreshed
// id_token's tid/oid against the sign-in id_token.
func probeRefreshRotation(s *spike) (string, string) {
	hash := func(v string) [32]byte { return sha256.Sum256([]byte(v)) }
	prev := hash(s.tok.refresh)
	var rotated []bool
	var answers []map[string]any
	sameIdentity := true
	for i := 0; i < 2; i++ {
		t, te, err := refreshGrant(s.ctx, s.hc, s.tok.refresh, baseScopes)
		if err != nil {
			return statusFail, fmt.Sprintf("refresh %d transport: %v", i+1, err)
		}
		if te != nil {
			s.note("token_error", te)
			return statusFail, fmt.Sprintf("refresh %d: %s", i+1, te.Error())
		}
		answers = append(answers, t.safe)
		rotated = append(rotated, t.refresh != "" && hash(t.refresh) != prev)
		if c := idClaims(t.idToken); c != nil {
			sameIdentity = sameIdentity && gs(c, "tid") == gs(s.firstClaims, "tid") && gs(c, "oid") == gs(s.firstClaims, "oid")
		}
		if t.refresh == "" {
			t.refresh = s.tok.refresh
		}
		s.tok = t
		prev = hash(t.refresh)
	}
	s.note("token_answers", answers)
	s.note("refresh_token_changed", rotated)
	s.note("grant_identity_tid_oid_stable", sameIdentity)
	return statusInfo, fmt.Sprintf("refresh_token changed on refresh 1=%v, 2=%v; expires_in %v; refreshed id_token tid.oid equal to sign-in=%v",
		rotated[0], rotated[1], answers[len(answers)-1]["expires_in"], sameIdentity)
}
