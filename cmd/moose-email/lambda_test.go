package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-lambda-go/events"

	"github.com/change-fabric/moose/internal/accounts/connect"
	"github.com/change-fabric/moose/internal/accounts/store"
)

func gwEvent(method, path, token, body string) json.RawMessage {
	req := events.APIGatewayV2HTTPRequest{
		Version: "2.0", RawPath: path, Body: body,
		Headers: map[string]string{"host": "moose.example.org", "content-type": "application/json", "accept": "application/json, text/event-stream"},
		RequestContext: events.APIGatewayV2HTTPRequestContext{
			DomainName: "moose.example.org",
			HTTP:       events.APIGatewayV2HTTPRequestContextHTTPDescription{Method: method, Path: path, Protocol: "HTTP/1.1"},
		},
	}
	if token != "" {
		req.Headers["authorization"] = "Bearer " + token
	}
	b, _ := json.Marshal(req)
	return b
}

func invoke(t *testing.T, h func(context.Context, json.RawMessage) (any, error), ev json.RawMessage) events.APIGatewayV2HTTPResponse {
	t.Helper()
	out, err := h(context.Background(), ev)
	if err != nil {
		t.Fatal(err)
	}
	res, ok := out.(events.APIGatewayV2HTTPResponse)
	if !ok {
		t.Fatalf("result is %T, want an API Gateway v2 response", out)
	}
	return res
}

// One API Gateway v2 event carrying an MCP tools/call reaches the tool through
// the bearer check, and one REST event reaches the plain handlers.
func TestLambdaServesMCPAndRESTEvents(t *testing.T) {
	cfg := oauthConfig(t)
	ctx := context.Background()
	w, err := buildConnect(ctx, cfg, quiet, noAWS)
	if err != nil || w == nil || w.oauth == nil {
		t.Fatalf("buildConnect = %v, %v", w, err)
	}
	defer w.store.Close()
	now := time.Now().UTC()
	acct := store.Account{Owner: "pat", ID: "acc_one", Provider: store.ProviderGoogle, ProviderUID: "a@example.com", Address: "a@example.com", Nickname: "Work", Status: store.StatusOK, HourlyCap: 10, Created: now, Updated: now}
	if err := w.store.CreateAccount(ctx, acct); err != nil {
		t.Fatal(err)
	}
	err = w.store.CreateSession(ctx, store.Session{
		Hash: store.HashSecret("tok-pat"), Kind: store.SessionAccess, Owner: "pat", ClientID: "c", FamilyID: "f",
		Audience: w.oauth.Resource(), Scope: "mcp", Created: now, Expires: now.Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	mounts := append([]mount{{connect.Prefix, w.connect.Handler()}}, oauthMounts(w.oauth)...)
	h := lambdaHandler(newHandlerAuth("t", w.oauth.Protect, registerTools(w, cfg), mounts...), nil, nil, quietLog(), io.Discard)

	call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"email_list_accounts","arguments":{}}}`
	res := invoke(t, h, gwEvent("POST", "/email/mcp", "tok-pat", call))
	if res.StatusCode != 200 || !strings.Contains(res.Body, "acc_one") || strings.Contains(res.Body, `"isError":true`) {
		t.Fatalf("MCP call: %d %s", res.StatusCode, res.Body)
	}

	if res := invoke(t, h, gwEvent("POST", "/email/mcp", "", call)); res.StatusCode != 401 {
		t.Errorf("MCP call without a token: %d, want 401", res.StatusCode)
	}

	rest := invoke(t, h, gwEvent("GET", "/healthz", "", ""))
	if rest.StatusCode != 200 || rest.Body != `{"ok":true}` {
		t.Errorf("REST call: %d %q", rest.StatusCode, rest.Body)
	}
	if rest.Headers["Strict-Transport-Security"] == "" {
		t.Error("the Lambda response lost the HSTS header")
	}
	if res := invoke(t, h, gwEvent("GET", "/.well-known/oauth-protected-resource", "", "")); res.StatusCode != 200 || !strings.Contains(res.Body, "resource") {
		t.Errorf("metadata via the Lambda: %d %s", res.StatusCode, res.Body)
	}
}

// An account logo is binary both ways. API Gateway hands the upload over as
// base64 and expects the picture back as base64, or the bytes are mangled.
func TestLambdaCarriesBinaryBothWays(t *testing.T) {
	raw := []byte("\x89PNG\r\n\x1a\n\x00\xff\xfe")
	var got []byte
	h := lambdaHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(raw)
	}), nil, nil, quietLog(), io.Discard)
	var ev events.APIGatewayV2HTTPRequest
	if err := json.Unmarshal(gwEvent("PUT", "/connect/api/accounts/a/logo", "", base64.StdEncoding.EncodeToString(raw)), &ev); err != nil {
		t.Fatal(err)
	}
	ev.IsBase64Encoded = true
	b, _ := json.Marshal(ev)
	res := invoke(t, h, b)
	if string(got) != string(raw) {
		t.Errorf("the handler read %q", got)
	}
	if body, err := base64.StdEncoding.DecodeString(res.Body); !res.IsBase64Encoded || err != nil || string(body) != string(raw) {
		t.Errorf("response base64 %v, body %q", res.IsBase64Encoded, res.Body)
	}
}
