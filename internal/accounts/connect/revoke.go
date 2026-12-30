package connect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/change-fabric/moose/internal/accounts/envelope"
	"github.com/change-fabric/moose/internal/accounts/store"
)

const (
	googleRevokeURL = "https://oauth2.googleapis.com/revoke"
	// revokeTimeout bounds the call a disconnect waits for.
	revokeTimeout = 5 * time.Second
	// googleKept is the redirect's access parameter, and the API's, when moose
	// deleted its tokens but Google did not confirm that it dropped the grant.
	googleKept = "kept"
)

// RevokeFunc withdraws at the provider the grant behind a refresh token.
type RevokeFunc func(ctx context.Context, refresh string) error

// GoogleRevoke is the production RevokeFunc. Google drops every scope the person
// granted to the Google Cloud project, whichever of its clients asked. A token
// Google no longer knows is an error: a password change or Google's token limit
// also kills a token, and leaves the grant in place. endpoint "" is Google's own.
func GoogleRevoke(hc *http.Client, endpoint string) RevokeFunc {
	if endpoint == "" {
		endpoint = googleRevokeURL
	}
	return func(ctx context.Context, refresh string) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(url.Values{"token": {refresh}}.Encode()))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		res, err := hc.Do(req)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if res.StatusCode == http.StatusOK {
			return nil
		}
		var e struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&e)
		return fmt.Errorf("google revoke: status %d, error %q", res.StatusCode, e.Error)
	}
}

// revokeGrant withdraws a's Google grant with the credential a carried before it
// was deleted. Left in place, Google's next consent screen lists only what is
// new, so a calendar granted earlier is missing from it. It reports whether the
// grant may still be there. A closed browser tab does not stop it.
func (s *Server) revokeGrant(ctx context.Context, a store.Account) (kept bool) {
	if accountProvider(a) != ProviderGoogle || len(a.RefreshToken) == 0 {
		return false
	}
	if s.d.RevokeGoogle == nil {
		return true
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), revokeTimeout)
	defer cancel()
	refresh, err := s.d.Seal.Open(ctx, a.RefreshToken, envelope.Context{Owner: a.Owner, AccountID: a.ID})
	if err == nil {
		err = s.d.RevokeGoogle(ctx, string(refresh))
	}
	if err != nil {
		s.d.Log.Warn("connect: google grant not revoked", "account", a.ID, "timeout", errors.Is(err, context.DeadlineExceeded), "err", err.Error())
		return true
	}
	return false
}
