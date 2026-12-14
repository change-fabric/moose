package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/change-fabric/moose/internal/accounts/store"
	emaildynamo "github.com/change-fabric/moose/internal/accounts/store/dynamo"
	"github.com/change-fabric/moose/internal/accounts/store/sqlite"
	"github.com/change-fabric/moose/internal/approver/api"
	"github.com/change-fabric/moose/internal/calendar/inviteflow"
	"github.com/change-fabric/moose/internal/email/outbox"
	"github.com/change-fabric/moose/internal/email/sendflow"
	"github.com/change-fabric/moose/internal/email/sendflow/flowtest"
)

const (
	// policyFile holds every grant the sweeper has on the email table, as IAM
	// statements with ${table_arn} for the table's ARN.
	policyFile = "../../deploy/terraform/email/sweeper-dynamo-policy.json"
	tfFile     = "../../deploy/terraform/email/attachments.tf"
	// templateCall is the one line of the sweeper's policy document that may
	// name the table: it merges policyFile whole.
	templateCall = `source_policy_documents = [jsonencode(jsondecode(templatefile("${path.module}/sweeper-dynamo-policy.json", { table_arn = aws_dynamodb_table.email.arn })))]`

	tableARN = "arn:aws:dynamodb:us-east-1:111122223333:table/moose-email-test"
	indexARN = tableARN + "/index/g1-index"
)

// statement is one IAM statement of policyFile. Action and Resource are
// single strings: a list does not decode, so each statement grants one action
// on one resource.
type statement struct {
	Sid       string
	Effect    string
	Action    string
	Resource  string
	Condition map[string]map[string][]string `json:",omitempty"`
}

type document struct {
	Version   string
	Statement []statement
}

// loadPolicy renders policyFile as Terraform does and decodes it strictly: an
// unknown field (NotAction, NotResource, Principal) or another placeholder
// fails.
func loadPolicy(raw []byte) (document, error) {
	text := strings.ReplaceAll(string(raw), "${table_arn}", tableARN)
	if strings.Contains(text, "${") || strings.Contains(text, "%{") {
		return document{}, fmt.Errorf("%s has a template expression other than ${table_arn}", policyFile)
	}
	dec := json.NewDecoder(bytes.NewReader([]byte(text)))
	dec.DisallowUnknownFields()
	var doc document
	if err := dec.Decode(&doc); err != nil {
		return document{}, err
	}
	return doc, nil
}

var (
	// namedAction is one DynamoDB action, no wildcard.
	namedAction = regexp.MustCompile(`^dynamodb:[A-Z][A-Za-z]+$`)
	// tablePattern is one row family: an upper-case prefix ending in # and a
	// trailing *. A bare * or a prefix without its # would reach other families.
	tablePattern = regexp.MustCompile(`^[A-Z]+#\*$`)
)

// shapeProblems checks the statement set: each statement allows one named
// DynamoDB action; a table statement is on the table ARN under a LeadingKeys
// condition of row-family prefixes, one per action; and there is exactly one
// index statement, an unconditioned Query on g1-index.
func shapeProblems(doc document) []string {
	var out []string
	if doc.Version != "2012-10-17" {
		out = append(out, "policy version is "+doc.Version)
	}
	sids, actions, index := map[string]bool{}, map[string]bool{}, 0
	for _, s := range doc.Statement {
		where := fmt.Sprintf("statement %q", s.Sid)
		if s.Sid == "" || sids[s.Sid] {
			out = append(out, where+": the sid is empty or repeated")
		}
		sids[s.Sid] = true
		if s.Effect != "Allow" {
			out = append(out, where+": effect is "+s.Effect)
		}
		if !namedAction.MatchString(s.Action) {
			out = append(out, where+": action "+s.Action+" is not one named DynamoDB action")
		}
		switch s.Resource {
		case tableARN:
			if actions[s.Action] {
				out = append(out, where+": a second table statement for "+s.Action)
			}
			actions[s.Action] = true
			like, ok := s.Condition["ForAllValues:StringLike"]
			keys, ok2 := like["dynamodb:LeadingKeys"]
			if len(s.Condition) != 1 || !ok || len(like) != 1 || !ok2 || len(keys) == 0 {
				out = append(out, where+": a table statement needs exactly ForAllValues:StringLike on dynamodb:LeadingKeys")
			}
			for _, k := range keys {
				if !tablePattern.MatchString(k) {
					out = append(out, fmt.Sprintf("%s: %q is not one row family (%s)", where, k, tablePattern))
				}
			}
		case indexARN:
			index++
			if s.Action != "dynamodb:Query" || s.Condition != nil {
				out = append(out, where+": the index statement is an unconditioned dynamodb:Query")
			}
		default:
			out = append(out, where+": resource "+s.Resource+" is neither the table nor g1-index")
		}
	}
	if index != 1 {
		out = append(out, fmt.Sprintf("%d index statements, want 1", index))
	}
	return out
}

// tableGrants is the prefixes each table statement allows, by action.
func tableGrants(doc document) map[string][]string {
	out := map[string][]string{}
	for _, s := range doc.Statement {
		if s.Resource == tableARN {
			out[s.Action] = append(out[s.Action], s.Condition["ForAllValues:StringLike"]["dynamodb:LeadingKeys"]...)
		}
	}
	return out
}

func readPolicy(t *testing.T) document {
	t.Helper()
	raw, err := os.ReadFile(policyFile)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := loadPolicy(raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range shapeProblems(doc) {
		t.Error(p)
	}
	return doc
}

// recorder notes the IAM action and partition key (pk) of every table call,
// each item of a transaction on its own, and the g1 value of every Query of
// the index.
type recorder struct {
	store.Backend
	table map[string][]string
	index []string
	err   error
}

func (r *recorder) Get(ctx context.Context, pk, sk string) (store.Item, bool, error) {
	r.table["dynamodb:GetItem"] = append(r.table["dynamodb:GetItem"], pk)
	return r.Backend.Get(ctx, pk, sk)
}

func (r *recorder) Query(ctx context.Context, pk, skPrefix string) ([]store.Item, error) {
	r.table["dynamodb:Query"] = append(r.table["dynamodb:Query"], pk)
	return r.Backend.Query(ctx, pk, skPrefix)
}

func (r *recorder) QueryIndex(ctx context.Context, g1 string) ([]store.Item, error) {
	r.index = append(r.index, g1)
	return r.Backend.QueryIndex(ctx, g1)
}

func (r *recorder) Scan(ctx context.Context, pkPrefix string, fn func(store.Item) error) error {
	r.table["dynamodb:Scan"] = append(r.table["dynamodb:Scan"], pkPrefix)
	return r.Backend.Scan(ctx, pkPrefix, fn)
}

func (r *recorder) Transact(ctx context.Context, ops []store.Op) error {
	for _, op := range ops {
		action, err := emaildynamo.ActionFor(op.Kind)
		if err != nil {
			r.err = err
		}
		r.table[action] = append(r.table[action], op.Item.PK)
	}
	return r.Backend.Transact(ctx, ops)
}

// like is IAM StringLike for the patterns the file uses: a trailing * or none.
func like(pattern, key string) bool {
	if p, ok := strings.CutSuffix(pattern, "*"); ok {
		return strings.HasPrefix(key, p)
	}
	return pattern == key
}

// problems lists every key no prefix of its action allows (prod would deny
// it) and every prefix no key used (the grant is wider than the code).
func problems(policy, got map[string][]string) []string {
	var out []string
	for action, keys := range got {
		for _, k := range keys {
			allowed := false
			for _, p := range policy[action] {
				allowed = allowed || like(p, k)
			}
			if !allowed {
				out = append(out, fmt.Sprintf("the sweeper calls %s on %q, which %s does not allow", action, k, policyFile))
			}
		}
	}
	for action, patterns := range policy {
		for _, p := range patterns {
			used := false
			for _, k := range got[action] {
				used = used || like(p, k)
			}
			if !used {
				out = append(out, fmt.Sprintf("%s grants %s on %q, which the sweeper never uses", policyFile, action, p))
			}
		}
	}
	sort.Strings(out)
	return out
}

// The Lambda's send and outbox steps use exactly the table row families the
// policy grants them, action by action, and query the index only for the
// sweep and outbox values. The run covers the exercised recovery and outbox
// scenarios, not every branch: post-send recovery (a new trusted contact, a
// blocked one kept, a known mark, a contact batch a stalled call already
// claimed), abandoned post-send work, and outbox rows both retried and pushed.
func TestSweeperIAMMatchesTheKeysItUses(t *testing.T) {
	policy := tableGrants(readPolicy(t))
	ctx := context.Background()
	b, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "e.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	seed := store.New(b)
	at := time.Now().UTC()
	sent := at.Add(-time.Hour)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(seed.CreateAccount(ctx, store.Account{Owner: "pat", ID: "acc_1", Provider: store.ProviderGoogle, ProviderUID: "me@x.org",
		Address: "me@x.org", Nickname: "me", Status: store.StatusOK, Created: at, Updated: at,
		Services: map[string]store.ServiceGrant{store.ServiceCalendar: {Scopes: []string{
			"https://www.googleapis.com/auth/calendar.events", "https://www.googleapis.com/auth/calendar.readonly"}, GrantedAt: at}}}))
	must(seed.PutContact(ctx, store.Contact{AccountID: "acc_1", Address: "blocked@y.org", Trust: store.TrustBlocked, Updated: at}))
	payload, err := json.Marshal(api.EmailSendPayload{Owner: "pat", AccountID: "acc_1", FromAddress: "me@x.org",
		Recipients:   []string{"new@y.org", "blocked@y.org", "known@y.org"},
		TrustChanges: []api.TrustChange{{Address: "new@y.org", To: store.TrustTrusted}, {Address: "blocked@y.org", To: store.TrustTrusted}}})
	must(err)
	for _, id := range []string{"apr_ok", "apr_claimed", "apr_gone"} {
		if id != "apr_gone" {
			_, _, err := seed.CreateApproval(ctx, store.Approval{ID: id, Owner: "pat", Kind: store.KindEmailSend, AccountID: "acc_1",
				IdempotencyKey: "idem_" + id, Payload: payload, Status: store.ApprovalConsumed}, sent)
			must(err)
		}
		must(seed.ClaimSend(ctx, store.SendRow{RequestID: id, Owner: "pat", AccountID: "acc_1", Created: sent}, 9))
		_, err := seed.AdvanceSend(ctx, id, store.SendClaimed, store.SendSent, "m_"+id, sent)
		must(err)
	}
	// A stalled original call already claimed this request's contact batch.
	_, err = seed.ApplyContactBatch(ctx, store.ContactBatchRow{RequestID: "apr_claimed", Owner: "pat", AccountID: "acc_1", Created: sent}, []string{"new@y.org"})
	must(err)

	// An invite enable and a contact trust batch the owner approved after the
	// agent had gone.
	fa := flowtest.New()
	acct, err := seed.GetAccount(ctx, "pat", "acc_1")
	must(err)
	inv, err := (&inviteflow.Service{Store: seed, Approver: fa, Log: quiet()}).RequestEnable(ctx, acct, acct.Address)
	must(err)
	trust, err := (&sendflow.Service{Store: seed, Approver: fa, Log: quiet()}).ProposeTrust(ctx, acct, []string{"friend@y.org"})
	must(err)
	fa.Approve(inv.RequestID)
	fa.Approve(trust.RequestID)

	rec := &recorder{Backend: b, table: map[string][]string{}}
	st := store.New(rec)
	rep, err := newSendSweeper(st, quiet()).SweepSends(ctx)
	if err != nil || rep.Recovered != 2 || rep.Abandoned != 1 {
		t.Fatalf("send step = %+v %v, want two recovered and one abandoned", rep, err)
	}
	arep, err := newApprovalSweeper(st, fa, fa.PublicKeyPEM(), flowtest.RPID, quiet()).Sweep(ctx)
	if err != nil || arep.Applied != 2 || arep.Settled != 4 {
		t.Fatalf("approval step = %+v %v, want the invite and trust applied, and all four settled (the two consumed sends too)", arep, err)
	}
	clk := at
	ap := &flakyApprover{down: true}
	run := &outbox.Runner{Store: st, Push: ap, Now: func() time.Time { return clk }, Log: quiet()}
	must(runOutbox(ctx, quiet(), run)) // the approver is down: rows are rewritten
	clk, ap.down = clk.Add(24*time.Hour), false
	must(runOutbox(ctx, quiet(), run)) // it is back: rows are pushed and deleted
	if rows, _ := seed.ListOutbox(ctx); len(rows) != 0 || len(ap.got) == 0 {
		t.Fatalf("outbox after the retry = %d rows, %d pushed, want all pushed", len(rows), len(ap.got))
	}
	must(rec.err)

	for _, p := range problems(policy, rec.table) {
		t.Error(p)
	}
	idx := append([]string(nil), rec.index...)
	sort.Strings(idx)
	// The approval step lists the sweep markers; the invite apply also reads
	// the account's enable requests, as the agent's call does.
	const wantIndex = "APPRACCT#acc_1#account-invite-enable,APPRSWEEP,OUTBOX,SENDSWEEP"
	if got := strings.Join(slices.Compact(idx), ","); got != wantIndex {
		t.Errorf("index queries = %s, want %s", got, wantIndex)
	}
	if t.Failed() {
		for action, keys := range rec.table {
			sort.Strings(keys)
			t.Logf("used %s: %v", action, keys)
		}
	}
}

// Every way of widening the policy file fails to load or fails its shape.
func TestSweeperPolicyRejectsBroadStatements(t *testing.T) {
	raw, err := os.ReadFile(policyFile)
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	if doc, err := loadPolicy(raw); err != nil || len(shapeProblems(doc)) != 0 {
		t.Fatalf("the file as written: %v %v", err, shapeProblems(doc))
	}
	cond := "\"Condition\": {\n        \"ForAllValues:StringLike\": {\n          \"dynamodb:LeadingKeys\": [\"APPRSWEEP#*\", \"OUTBOX#*\"]\n        }\n      }"
	for name, c := range map[string][2]string{
		"ACCT#* to *":            {`["ACCT#*", "APPR#*", "APPRSWEEP#*"`, `["*", "APPR#*", "APPRSWEEP#*"`},
		"AUDIT#* to AUDIT*":      {`"AUDIT#*"`, `"AUDIT*"`},
		"exact key":              {`"SEND#*"]`, `"SEND#x"]`},
		"dynamodb:* action":      {`"dynamodb:GetItem"`, `"dynamodb:*"`},
		"Get* action":            {`"dynamodb:GetItem"`, `"dynamodb:Get*"`},
		"* action":               {`"dynamodb:DeleteItem"`, `"*"`},
		"non-dynamodb action":    {`"dynamodb:DeleteItem"`, `"s3:DeleteObject"`},
		"action list":            {`"Action": "dynamodb:DeleteItem"`, `"Action": ["dynamodb:DeleteItem", "dynamodb:Scan"]`},
		"* resource":             {`"Resource": "${table_arn}/index/g1-index"`, `"Resource": "*"`},
		"index/* resource":       {`"${table_arn}/index/g1-index"`, `"${table_arn}/index/*"`},
		"resource list":          {`"Resource": "${table_arn}/index/g1-index"`, `"Resource": ["${table_arn}", "${table_arn}/index/g1-index"]`},
		"another placeholder":    {`"Resource": "${table_arn}/index/g1-index"`, `"Resource": "${other_arn}"`},
		"unconditioned table":    {`"Resource": "${table_arn}",` + "\n      " + cond, `"Resource": "${table_arn}"`},
		"conditioned index":      {`"Resource": "${table_arn}/index/g1-index"`, `"Resource": "${table_arn}/index/g1-index", ` + cond},
		"NotAction":              {`"Action": "dynamodb:DeleteItem"`, `"NotAction": "dynamodb:DeleteItem"`},
		"lower-case effect":      {`"Effect": "Allow",` + "\n      \"Action\": \"dynamodb:Query\"", `"Effect": "allow",` + "\n      \"Action\": \"dynamodb:Query\""},
		"second index statement": {`"Sid": "IndexQuery"`, `"Sid": "IndexScan", "Effect": "Allow", "Action": "dynamodb:Query", "Resource": "${table_arn}/index/g1-index"}, {"Sid": "IndexQuery"`},
		"repeated table action":  {`"Action": "dynamodb:DeleteItem"`, `"Action": "dynamodb:GetItem"`},
		"StringLike only":        {`"ForAllValues:StringLike": {` + "\n          \"dynamodb:LeadingKeys\": [\"APPRSWEEP#*\", \"OUTBOX#*\"]", `"StringLike": {` + "\n          \"dynamodb:LeadingKeys\": [\"APPRSWEEP#*\", \"OUTBOX#*\"]"},
	} {
		bad := strings.Replace(src, c[0], c[1], 1)
		if bad == src {
			t.Fatalf("%s: the mutation did not apply", name)
		}
		doc, err := loadPolicy([]byte(bad))
		if err == nil && len(shapeProblems(doc)) == 0 {
			t.Errorf("%s: the widened policy passed", name)
		}
	}
}

// docProblems checks that the sweeper's policy document in attachments.tf
// names DynamoDB or the email table nowhere but the one templatefile line, so
// policyFile is the only place a grant on the table can live.
func docProblems(src string) []string {
	start := strings.Index(src, `data "aws_iam_policy_document" "sweeper" {`)
	end := strings.Index(src, `module "sweeper" {`)
	if start < 0 || end < start {
		return []string{"attachments.tf has no sweeper policy document before the sweeper module"}
	}
	doc := src[start:end]
	if n := strings.Count(doc, templateCall); n != 1 {
		return []string{fmt.Sprintf("the sweeper policy merges the policy file %d times, want once with exactly %s", n, templateCall)}
	}
	rest := strings.ToLower(strings.Replace(doc, templateCall, "", 1))
	var out []string
	for _, bad := range []string{"dynamodb", "aws_dynamodb_table.email"} {
		if strings.Contains(rest, bad) {
			out = append(out, fmt.Sprintf("the sweeper policy names %q outside the templatefile line", bad))
		}
	}
	return out
}

func TestSweeperDocumentHasNoOtherDynamoGrant(t *testing.T) {
	raw, err := os.ReadFile(tfFile)
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	for _, p := range docProblems(src) {
		t.Error(p)
	}
	anchor := "  statement {\n    sid       = \"ServiceSecret\""
	insert := func(s string) string { return strings.Replace(src, anchor, s+"\n\n"+anchor, 1) }
	for name, bad := range map[string]string{
		"dynamodb action":     insert("  statement {\n    actions   = [\"dynamodb:*\"]\n    resources = [\"*\"]\n  }"),
		"table ARN resource":  insert("  statement {\n    actions   = [\"*\"]\n    resources = [aws_dynamodb_table.email.arn]\n  }"),
		"computed actions":    insert("  statement {\n    actions   = local.everything\n    resources = [\"${aws_dynamodb_table.email.arn}/*\"]\n  }"),
		"upper-case DynamoDB": insert("  statement {\n    actions   = [\"DynamoDB:Scan\"]\n    resources = [\"*\"]\n  }"),
		"second templatefile": insert("  " + templateCall),
		"no templatefile":     strings.Replace(src, templateCall, "", 1),
		"edited templatefile": strings.Replace(src, templateCall, strings.Replace(templateCall, "aws_dynamodb_table.email.arn", `"*"`, 1), 1),
	} {
		if bad == src {
			t.Fatalf("%s: the mutation did not apply", name)
		}
		if len(docProblems(bad)) == 0 {
			t.Errorf("%s: the document passed", name)
		}
	}
}
