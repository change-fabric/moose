package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-lambda-go/events"

	"github.com/change-fabric/moose/internal/accounts/store"
)

const publicOrigin = "https://moose.example.org"

func gwEvent(method, path, token, body string) events.APIGatewayV2HTTPRequest {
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
	return req
}

// One API Gateway v2 event carrying an MCP tools/call reaches the calendar
// tool through the bearer check, and one REST event reaches /healthz.
func TestLambdaServesMCPAndRESTEvents(t *testing.T) {
	cfg := baseConfig(t)
	cfg.Email.BaseURL = publicOrigin
	ctx := context.Background()
	w, err := buildWiring(ctx, cfg, quiet, noAWS)
	if err != nil {
		t.Fatal(err)
	}
	defer w.store.Close()
	now := time.Now()
	acct := store.Account{Owner: "pat", ID: "acc_one", Provider: store.ProviderGoogle, ProviderUID: "a@example.com", Address: "a@example.com", Nickname: "One", Status: store.StatusOK, HourlyCap: 10, Created: now, Updated: now,
		Services: map[string]store.ServiceGrant{store.ServiceCalendar: {Scopes: []string{"https://www.googleapis.com/auth/calendar.events", "https://www.googleapis.com/auth/calendar.readonly"}, GrantedAt: now}}}
	if err := w.store.CreateAccount(ctx, acct); err != nil {
		t.Fatal(err)
	}
	mintToken(t, w.store, "mat_calendar", "pat", publicOrigin+"/calendar/mcp")
	h := lambdaHandler(newHandler("t", w.protect, registerTools(w, cfg)))

	call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"calendar_list_accounts","arguments":{}}}`
	res, err := h(ctx, gwEvent("POST", "/calendar/mcp", "mat_calendar", call))
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != 200 || !strings.Contains(res.Body, "a@example.com") || strings.Contains(res.Body, `"isError":true`) {
		t.Fatalf("MCP call: %d %s", res.StatusCode, res.Body)
	}

	res, err = h(ctx, gwEvent("POST", "/calendar/mcp", "", call))
	if err != nil || res.StatusCode != 401 {
		t.Errorf("MCP call without a token: %d, %v, want 401", res.StatusCode, err)
	}

	res, err = h(ctx, gwEvent("GET", "/healthz", "", ""))
	if err != nil || res.StatusCode != 200 || res.Body != `{"ok":true}` {
		t.Errorf("REST call: %d %q, %v", res.StatusCode, res.Body, err)
	}
	if res.Headers["Strict-Transport-Security"] == "" {
		t.Error("the Lambda response lost the HSTS header")
	}
}
