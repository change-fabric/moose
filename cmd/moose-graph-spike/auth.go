//go:build spike

package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	clientID  = "7303d1a4-ad05-4858-bba0-f6886af9206c"
	authority = "https://login.microsoftonline.com/common/oauth2/v2.0"
	// msaTenant is the fixed tid of every personal Microsoft account.
	msaTenant = "9188040d-6c67-4c5b-b112-36a304b66dad"
)

// baseScopes leaves out Calendars.Read.Shared: the code assumes a personal
// account cannot hold it, and msa-calendar-shared-scope asks for it separately.
var baseScopes = []string{"openid", "profile", "email", "offline_access", "User.Read", "Mail.ReadWrite", "Mail.Send", "Calendars.ReadWrite"}

// tokenSet lives only in memory. Nothing in it is ever printed or written;
// safe holds the non-secret fields of the answer for evidence.
type tokenSet struct {
	access, refresh, idToken string
	scope                    string
	safe                     map[string]any
}

type tokenError struct {
	Status     int    `json:"status"`
	Code       string `json:"error"`
	Desc       string `json:"error_description"`
	ErrorCodes []int  `json:"error_codes,omitempty"`
}

func (e *tokenError) Error() string {
	return fmt.Sprintf("%d %s: %s", e.Status, e.Code, firstLine(e.Desc))
}

func firstLine(s string) string {
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		return s[:i]
	}
	return s
}

func postForm(ctx context.Context, hc *http.Client, endpoint string, form url.Values) (int, map[string]any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, authority+"/"+endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := hc.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return resp.StatusCode, nil, fmt.Errorf("token endpoint answered %d with non-JSON body", resp.StatusCode)
	}
	return resp.StatusCode, m, nil
}

// parseToken splits a token answer into secrets (kept in memory) and the
// non-secret fields recorded as evidence.
func parseToken(status int, m map[string]any) (*tokenSet, *tokenError) {
	if e, _ := m["error"].(string); e != "" {
		te := &tokenError{Status: status, Code: e}
		te.Desc, _ = m["error_description"].(string)
		if codes, ok := m["error_codes"].([]any); ok {
			for _, c := range codes {
				if f, ok := c.(float64); ok {
					te.ErrorCodes = append(te.ErrorCodes, int(f))
				}
			}
		}
		return nil, te
	}
	t := &tokenSet{safe: map[string]any{}}
	t.access, _ = m["access_token"].(string)
	t.refresh, _ = m["refresh_token"].(string)
	t.idToken, _ = m["id_token"].(string)
	t.scope, _ = m["scope"].(string)
	for _, k := range []string{"token_type", "scope", "expires_in", "ext_expires_in", "refresh_token_expires_in"} {
		if v, ok := m[k]; ok {
			t.safe[k] = v
		}
	}
	t.safe["has_access_token"] = t.access != ""
	t.safe["has_refresh_token"] = t.refresh != ""
	t.safe["has_id_token"] = t.idToken != ""
	return t, nil
}

// deviceLogin runs the OAuth 2.0 device authorization grant against /common.
// No client secret and no redirect URI.
func deviceLogin(ctx context.Context, hc *http.Client, scopes []string) (*tokenSet, error) {
	status, m, err := postForm(ctx, hc, "devicecode", url.Values{
		"client_id": {clientID},
		"scope":     {strings.Join(scopes, " ")},
	})
	if err != nil {
		return nil, fmt.Errorf("devicecode: %w", err)
	}
	if _, te := parseToken(status, m); te != nil {
		return nil, fmt.Errorf("devicecode: %w", te)
	}
	deviceCode, _ := m["device_code"].(string)
	userCode, _ := m["user_code"].(string)
	verifyURI, _ := m["verification_uri"].(string)
	interval := intOf(m["interval"], 5)
	expiresIn := intOf(m["expires_in"], 900)

	fmt.Fprintf(os.Stderr, "\n==============================================================\n")
	fmt.Fprintf(os.Stderr, "  Sign in to Microsoft\n\n")
	fmt.Fprintf(os.Stderr, "  1. Open:       %s\n", verifyURI)
	fmt.Fprintf(os.Stderr, "  2. Enter code: %s\n\n", userCode)
	fmt.Fprintf(os.Stderr, "  Code expires in %d minutes. Waiting...\n", expiresIn/60)
	fmt.Fprintf(os.Stderr, "==============================================================\n\n")

	deadline := time.Now().Add(time.Duration(expiresIn) * time.Second)
	for {
		if time.Now().After(deadline) {
			return nil, errors.New("device code expired before sign-in finished")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Duration(interval) * time.Second):
		}
		status, m, err := postForm(ctx, hc, "token", url.Values{
			"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
			"client_id":   {clientID},
			"device_code": {deviceCode},
		})
		if err != nil {
			return nil, fmt.Errorf("token poll: %w", err)
		}
		t, te := parseToken(status, m)
		if te == nil {
			fmt.Fprintln(os.Stderr, "Signed in.")
			return t, nil
		}
		switch te.Code {
		case "authorization_pending":
		case "slow_down":
			interval += 5
		case "expired_token":
			return nil, errors.New("device code expired (expired_token); run again")
		default:
			return nil, fmt.Errorf("token poll: %w", te)
		}
	}
}

// refreshGrant redeems a refresh token, optionally for a different scope set.
func refreshGrant(ctx context.Context, hc *http.Client, rt string, scopes []string) (*tokenSet, *tokenError, error) {
	status, m, err := postForm(ctx, hc, "token", url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {clientID},
		"refresh_token": {rt},
		"scope":         {strings.Join(scopes, " ")},
	})
	if err != nil {
		return nil, nil, err
	}
	t, te := parseToken(status, m)
	return t, te, nil
}

// idClaims decodes the id_token payload without verifying the signature; it
// arrived over TLS straight from the token endpoint.
func idClaims(idToken string) map[string]any {
	parts := strings.Split(idToken, ".")
	if len(parts) != 3 {
		return nil
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(b, &m) != nil {
		return nil
	}
	return m
}

func intOf(v any, def int) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case string:
		var i int
		if _, err := fmt.Sscan(n, &i); err == nil {
			return i
		}
	}
	return def
}
