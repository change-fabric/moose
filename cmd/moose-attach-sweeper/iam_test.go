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
	"github.com/change-fabric/moose/internal/email/outbox"
)

const (
	// keysFile is the file the sweeper's IAM policy builds its table
	// statements and their dynamodb:LeadingKeys conditions from.
	keysFile = "../../deploy/terraform/email/sweeper-dynamo-keys.json"
	tfFile   = "../../deploy/terraform/email/attachments.tf"
)

// sweeperKeys is the keys file: per IAM action, the partition key patterns
// of the table rows the sweeper may touch.
type sweeperKeys struct {
	Table map[string][]string `json:"table"`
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

// tablePattern is one row family: an upper-case prefix ending in # and a
// trailing *. A bare * or a prefix without its # would reach other families.
var tablePattern = regexp.MustCompile(`^[A-Z]+#\*$`)

// problems lists every key no pattern of its action allows (prod would deny
// it), every pattern no key used (the grant is wider than the code) and every
// pattern of the wrong shape.
func problems(policy, got map[string][]string) []string {
	var out []string
	for action, keys := range got {
		for _, k := range keys {
			allowed := false
			for _, p := range policy[action] {
				allowed = allowed || like(p, k)
			}
			if !allowed {
				out = append(out, fmt.Sprintf("the sweeper calls %s on %q, which %s does not allow", action, k, keysFile))
			}
		}
	}
	for action, patterns := range policy {
		for _, p := range patterns {
			if !tablePattern.MatchString(p) {
				out = append(out, fmt.Sprintf("%s grants %s on %q, which is not one row family (%s)", keysFile, action, p, tablePattern))
			}
			used := false
			for _, k := range got[action] {
				used = used || like(p, k)
			}
			if !used {
				out = append(out, fmt.Sprintf("%s grants %s on %q, which the sweeper never uses", keysFile, action, p))
			}
		}
	}
	sort.Strings(out)
	return out
}

func readKeys(t *testing.T) sweeperKeys {
	t.Helper()
	raw, err := os.ReadFile(keysFile)
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields() // the index has no key list: its statement is unconditioned
	var policy sweeperKeys
	if err := dec.Decode(&policy); err != nil {
		t.Fatal(err)
	}
	return policy
}

func clone(m map[string][]string) map[string][]string {
	out := map[string][]string{}
	for k, v := range m {
		out[k] = append([]string(nil), v...)
	}
	return out
}

// The Lambda's send and outbox steps use exactly the table row families the
// IAM policy grants them, action by action, and query the index only for the
// sweep and outbox values. The run covers the exercised recovery and outbox
// scenarios, not every branch: post-send recovery (a new trusted contact, a
// blocked one kept, a known mark, a contact batch a stalled call already
// claimed), abandoned post-send work, and outbox rows both retried and pushed.
func TestSweeperIAMMatchesTheKeysItUses(t *testing.T) {
	policy := readKeys(t)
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
		Address: "me@x.org", Nickname: "me", Status: store.StatusOK, Created: at, Updated: at}))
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

	rec := &recorder{Backend: b, table: map[string][]string{}}
	st := store.New(rec)
	rep, err := newSendSweeper(st, quiet()).SweepSends(ctx)
	if err != nil || rep.Recovered != 2 || rep.Abandoned != 1 {
		t.Fatalf("send step = %+v %v, want two recovered and one abandoned", rep, err)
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

	for _, p := range problems(policy.Table, rec.table) {
		t.Error(p)
	}
	idx := append([]string(nil), rec.index...)
	sort.Strings(idx)
	if got := strings.Join(slices.Compact(idx), ","); got != "OUTBOX,SENDSWEEP" {
		t.Errorf("index queries = %s, want OUTBOX,SENDSWEEP", got)
	}
	if t.Failed() {
		for action, keys := range rec.table {
			sort.Strings(keys)
			t.Logf("used %s: %v", action, keys)
		}
	}
}

// A pattern wider than one row family fails, even though every key the
// sweeper uses still matches it.
func TestSweeperIAMRejectsOverBroadPatterns(t *testing.T) {
	policy := readKeys(t)
	got := map[string][]string{}
	for action, ps := range policy.Table {
		for _, p := range ps {
			got[action] = append(got[action], strings.TrimSuffix(p, "*")+"x")
		}
	}
	if ps := problems(policy.Table, got); len(ps) != 0 {
		t.Fatalf("the file as written: %v", ps)
	}
	widen := func(action, from, to string) map[string][]string {
		m := clone(policy.Table)
		for i, p := range m[action] {
			if p == from {
				m[action][i] = to
			}
		}
		return m
	}
	for name, wide := range map[string]map[string][]string{
		"ACCT#* to *":       widen("dynamodb:GetItem", "ACCT#*", "*"),
		"AUDIT#* to AUDIT*": widen("dynamodb:PutItem", "AUDIT#*", "AUDIT*"),
		"SEND#* to SEND#x":  widen("dynamodb:PutItem", "SEND#*", "SEND#x"),
	} {
		if len(problems(wide, got)) == 0 {
			t.Errorf("%s: the widened file passed", name)
		}
	}
}

var (
	// dynamoString is any quoted dynamodb: string: an action, a wildcard or
	// a condition key.
	dynamoString = regexp.MustCompile(`"dynamodb:[A-Za-z*]*"`)
	resourceList = regexp.MustCompile(`resources\s*=\s*\[([^\]]*)\]`)
	actionList   = regexp.MustCompile(`actions\s*=\s*\[([^\]]*)\]`)
	// exactAction is one named action of one service: no wildcard anywhere.
	// The only other entry allowed is statement.key, which takes its action
	// from the keys file.
	exactAction = regexp.MustCompile(`^"[a-z0-9-]+:[A-Za-z]+"$`)
	// allowedDynamoResources are the only resource lists a DynamoDB statement
	// may have: the table ARN alone, or g1-index alone.
	allowedDynamoResources = map[string]bool{
		`aws_dynamodb_table.email.arn`:                     true,
		`"${aws_dynamodb_table.email.arn}/index/g1-index"`: true,
	}
)

// policyProblems checks the sweeper's policy document in attachments.tf. The
// table grants come from the keys file alone (one dynamic statement on the
// table ARN under the LeadingKeys condition); the index has one unconditioned
// Query on g1-index. No other DynamoDB action, no wildcard action, no other
// DynamoDB resource and no bare "*" resource is written by hand.
func policyProblems(src string) []string {
	start := strings.Index(src, `data "aws_iam_policy_document" "sweeper" {`)
	end := strings.Index(src, `module "sweeper" {`)
	if start < 0 || end < start {
		return []string{"attachments.tf has no sweeper policy document before the sweeper module"}
	}
	var out []string
	if !strings.Contains(src, `sweeper_keys = jsondecode(file("${path.module}/sweeper-dynamo-keys.json"))`) {
		out = append(out, "attachments.tf does not read the keys file into local.sweeper_keys")
	}
	// Comments are dropped and whitespace folded, so only the HCL is compared.
	var code []string
	for _, line := range strings.Split(src[start:end], "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "#") {
			code = append(code, line)
		}
	}
	doc := regexp.MustCompile(`\s+`).ReplaceAllString(strings.Join(code, "\n"), " ")
	for _, want := range []string{
		`dynamic "statement" { for_each = local.sweeper_keys.table content { sid = "Table${replace(statement.key, "dynamodb:", "")}" actions = [statement.key] resources = [aws_dynamodb_table.email.arn] condition { test = "ForAllValues:StringLike" variable = "dynamodb:LeadingKeys" values = statement.value } } }`,
		`statement { sid = "IndexQuery" actions = ["dynamodb:Query"] resources = ["${aws_dynamodb_table.email.arn}/index/g1-index"] }`,
	} {
		if strings.Count(doc, want) != 1 {
			out = append(out, "the sweeper policy should hold exactly one "+want)
		}
	}
	var actions []string
	for _, s := range dynamoString.FindAllString(doc, -1) {
		switch {
		case strings.Contains(s, "*"):
			out = append(out, "the sweeper policy grants a wildcard DynamoDB action: "+s)
		case s == `"dynamodb:"` || s == `"dynamodb:LeadingKeys"`:
			// the sid prefix strip and the condition key
		default:
			actions = append(actions, s)
		}
	}
	if len(actions) != 1 || actions[0] != `"dynamodb:Query"` {
		out = append(out, fmt.Sprintf("the sweeper policy writes DynamoDB actions by hand: %v, want only the index Query", actions))
	}
	// Every actions or resources assignment must be a bracketed literal list,
	// so a computed value (actions = local.everything) cannot hide a grant.
	for _, attr := range []string{"actions", "resources"} {
		all := regexp.MustCompile(`\b`+attr+`\s*=`).FindAllStringIndex(doc, -1)
		listed := regexp.MustCompile(`\b`+attr+`\s*=\s*\[[^\]]*\]`).FindAllStringIndex(doc, -1)
		if len(all) != len(listed) {
			out = append(out, fmt.Sprintf("the sweeper policy has %d %s assignments but only %d are literal lists", len(all), attr, len(listed)))
		}
	}
	for _, m := range actionList.FindAllStringSubmatch(doc, -1) {
		list := strings.TrimSpace(m[1])
		if list == "statement.key" {
			continue // the table statements, whose action comes from the keys file
		}
		for _, a := range strings.Split(list, ",") {
			if a = strings.TrimSpace(a); !exactAction.MatchString(a) {
				out = append(out, fmt.Sprintf("the sweeper policy grants %s, which is not one named action: %s", a, m[0]))
			}
		}
	}
	for _, m := range resourceList.FindAllStringSubmatch(doc, -1) {
		list := strings.TrimSpace(m[1])
		for _, r := range strings.Split(list, ",") {
			if strings.TrimSpace(r) == `"*"` {
				out = append(out, `the sweeper policy names the bare "*" resource: `+m[0])
			}
		}
		if strings.Contains(list, "dynamodb") && !allowedDynamoResources[list] {
			out = append(out, "a DynamoDB statement of the sweeper policy names other resources: "+m[0])
		}
	}
	return out
}

func TestSweeperPolicyIsBuiltFromTheKeysFile(t *testing.T) {
	raw, err := os.ReadFile(tfFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range policyProblems(string(raw)) {
		t.Error(p)
	}
}

// Wildcard DynamoDB actions, and resources other than the table ARN or
// g1-index, fail whether added as a new statement or edited into one.
func TestSweeperPolicyRejectsWildcards(t *testing.T) {
	raw, err := os.ReadFile(tfFile)
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	anchor := "  statement {\n    sid       = \"IndexQuery\""
	extra := func(actions, resources string) string {
		stmt := "  statement {\n    actions   = [" + actions + "]\n    resources = [" + resources + "]\n  }\n\n"
		return strings.Replace(src, anchor, stmt+anchor, 1)
	}
	insert := func(stmt string) string { return strings.Replace(src, anchor, stmt+anchor, 1) }
	index := `resources = ["${aws_dynamodb_table.email.arn}/index/g1-index"]`
	for name, bad := range map[string]string{
		"dynamodb:* action":        extra(`"dynamodb:*"`, `aws_dynamodb_table.email.arn`),
		"dynamodb:Get* action":     extra(`"dynamodb:Get*"`, `aws_dynamodb_table.email.arn`),
		"* action on the table":    extra(`"*"`, `aws_dynamodb_table.email.arn`),
		"* among other actions":    strings.Replace(src, `actions   = ["dynamodb:Query"]`, `actions   = ["dynamodb:Query", "*"]`, 1),
		"s3:* action":              strings.Replace(src, `actions   = ["s3:DeleteObject"]`, `actions   = ["s3:*"]`, 1),
		"local action list":        extra(`local.everything`, `aws_dynamodb_table.email.arn`),
		"unbracketed actions":      insert("  statement {\n    actions   = local.everything\n    resources = [aws_dynamodb_table.email.arn]\n  }\n\n"),
		"unbracketed resources":    insert("  statement {\n    actions   = [\"dynamodb:Query\"]\n    resources = local.everything\n  }\n\n"),
		"statement.key with more":  strings.Replace(src, `actions   = [statement.key]`, `actions   = [statement.key, "s3:GetObject"]`, 1),
		"bare * resource":          strings.Replace(src, index, `resources = ["*"]`, 1),
		"index/* resource":         strings.Replace(src, index, `resources = ["${aws_dynamodb_table.email.arn}/index/*"]`, 1),
		"table and index together": strings.Replace(src, index, `resources = [aws_dynamodb_table.email.arn, "${aws_dynamodb_table.email.arn}/index/g1-index"]`, 1),
		"another table":            extra(`"dynamodb:Query"`, `aws_dynamodb_table.other.arn`),
		"literal dynamodb ARN":     extra(`"dynamodb:Query"`, `"arn:aws:dynamodb:*:*:table/*"`),
	} {
		if bad == src {
			t.Fatalf("%s: the mutation did not apply", name)
		}
		if len(policyProblems(bad)) == 0 {
			t.Errorf("%s: the widened policy passed", name)
		}
	}
}
