//go:build spike

package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func testRedactor() *redactor {
	r := newRedactor()
	r.addUser("Owner.Person@outlook.com")
	r.setAttendee("friend@gmail.com")
	r.addName("Owner Person")
	return r
}

func TestRedactValue(t *testing.T) {
	in := `{
	  "access_token": "eyJsecret", "refresh_token": "M.R3_secret", "id_token": "x.y.z",
	  "from": {"emailAddress": {"name": "Owner Person", "address": "owner.person@OUTLOOK.com"}},
	  "toRecipients": [{"emailAddress": {"name": "Friend", "address": "friend@gmail.com"}},
	                   {"emailAddress": {"name": "Stranger", "address": "someone@contoso.org"}},
	                   {"emailAddress": {"address": "cc@example.com"}}],
	  "subject": "Dinner on Friday",
	  "bodyPreview": "hi from Owner Person",
	  "internetMessageId": "<AB12@SN6PR.prod.outlook.com>",
	  "internetMessageHeaders": [
	    {"name": "Message-ID", "value": "<AB12@SN6PR.prod.outlook.com>"},
	    {"name": "X-Sender", "value": "owner.person@outlook.com"}
	  ],
	  "displayName": "Owner Person",
	  "note": "mail Owner Person at owner.person@outlook.com",
	  "nested": {"value": [{"subject": "moose spike draft", "body": {"contentType": "text", "content": "moose spike body"}}]}
	}`
	var v any
	if err := json.Unmarshal([]byte(in), &v); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(testRedactor().Value(v))
	out := string(b)

	for _, leak := range []string{"secret", "x.y.z", "outlook.com\"", "Owner", "gmail", "contoso", "Friend", "Stranger", "Dinner", "AB12"} {
		if strings.Contains(out, leak) {
			t.Errorf("output leaks %q: %s", leak, out)
		}
	}
	for _, want := range []string{
		userExample, attendeeExample, otherExample, "cc@example.com", redactedName,
		`"subject":"[redacted]"`, "moose spike draft", "moose spike body",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q: %s", want, out)
		}
	}
	// The same message id maps to the same placeholder everywhere.
	if strings.Count(out, "msgid-1@example.invalid") != 2 {
		t.Errorf("message id not mapped consistently: %s", out)
	}
	for _, k := range []string{"access_token", "refresh_token", "id_token"} {
		if strings.Contains(out, k) {
			t.Errorf("token key %q kept", k)
		}
	}
}

func TestRedactMIMEText(t *testing.T) {
	r := testRedactor()
	raw := "From: Owner Person <owner.person@outlook.com>\r\nTo: friend@gmail.com\r\nMessage-ID: <x1@host.example>\r\nReferences: <p1@a.b>\r\n <p2@a.b>\r\nSubject: moose spike\r\n"
	got := r.Text(raw)
	for _, leak := range []string{"Owner", "outlook.com", "gmail", "x1@", "p1@", "p2@"} {
		if strings.Contains(got, leak) {
			t.Errorf("MIME text leaks %q: %q", leak, got)
		}
	}
	if !strings.Contains(got, "From: Redacted Name <user@example.com>") || !strings.Contains(got, "To: attendee@example.com") {
		t.Errorf("addresses not mapped: %q", got)
	}
}
