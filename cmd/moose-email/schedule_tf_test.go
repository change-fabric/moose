package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const tfDir = "../../deploy/terraform/email"

// stagedSweepResources are the only resources var.microsoft_enabled may switch.
var stagedSweepResources = []string{
	`aws_cloudwatch_event_rule.email_staged_sweep`,
	`aws_cloudwatch_event_target.email_staged_sweep`,
	`aws_lambda_permission.email_staged_sweep`,
	`aws_lambda_function_event_invoke_config.email_staged_sweep`,
	`aws_cloudwatch_metric_alarm.staged_sends_account_unavailable`,
	`aws_cloudwatch_metric_alarm.staged_sends_errors`,
	`aws_cloudwatch_metric_alarm.staged_sweep_silent`,
}

// flagSuffix is the one uncounted read of the flag: it appends a note to the
// email Errors alarm description, and appends "" when the flag is off.
const flagSuffix = `${each.key == "email" && var.microsoft_enabled ? " Includes failed scheduled staged-send sweeps." : ""}"`

// microsoftSwitch is the provider switch itself, a local both functions merge.
const microsoftSwitch = "  microsoft_switch_env = { MOOSE_EMAIL_MICROSOFT_ENABLED = tostring(var.microsoft_enabled) }\n"

// comment is a whole-line # comment, dropped so prose never counts as a reference.
var comment = regexp.MustCompile(`(?m)^\s*#[^\n]*\n`)

var blockStart = regexp.MustCompile(`(?m)^(resource|data|module|variable|output|locals)\b[^\n]*\{\n`)

// tfBlocks splits every .tf file of the root into top-level blocks, keyed by
// "type.name" for resources and data, and by the header line otherwise.
func tfBlocks(t *testing.T) map[string]string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(tfDir, "*.tf"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no terraform files: %v", err)
	}
	header := regexp.MustCompile(`^(resource|data) "([^"]+)" "([^"]+)"`)
	out := map[string]string{}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		text := string(raw)
		idx := blockStart.FindAllStringIndex(text, -1)
		for i, loc := range idx {
			end := len(text)
			if i+1 < len(idx) {
				end = idx[i+1][0]
			}
			block := comment.ReplaceAllString(text[loc[0]:end], "")
			key := strings.SplitN(block, "\n", 2)[0]
			if m := header.FindStringSubmatch(key); m != nil {
				key = m[1] + "." + m[2] + "." + m[3]
				if m[1] == "resource" {
					key = m[2] + "." + m[3]
				}
			}
			out[key] += block // locals blocks share one key
		}
	}
	return out
}

// With microsoft_enabled false, no resource renders: each staged-sweep resource
// is counted on the flag, and the only other reads are the Errors alarm's note
// and the provider switch in the functions' environment. So no IAM grant
// depends on it, and a plan with the flag off adds no schedule or alarm.
func TestMicrosoftEnabledGatesOnlyTheStagedSweep(t *testing.T) {
	blocks := tfBlocks(t)
	var gated []string
	errorsAlarm := blocks["aws_cloudwatch_metric_alarm.function_errors"]
	if strings.Count(errorsAlarm, "var.microsoft_enabled") != 1 || !strings.Contains(errorsAlarm, flagSuffix) {
		t.Errorf("function_errors must read the flag only in its description suffix:\n%s", errorsAlarm)
	}
	delete(blocks, "aws_cloudwatch_metric_alarm.function_errors")
	if !strings.Contains(blocks["locals {"], microsoftSwitch) {
		t.Error("local.microsoft_switch_env does not set MOOSE_EMAIL_MICROSOFT_ENABLED from the flag")
	}
	blocks["locals {"] = strings.Replace(blocks["locals {"], microsoftSwitch, "", 1)
	for key, body := range blocks {
		if !strings.Contains(body, "var.microsoft_enabled") || strings.HasPrefix(key, `variable "microsoft_enabled"`) {
			continue
		}
		gated = append(gated, key)
		if !strings.Contains(body, "\n  count = var.microsoft_enabled ? 1 : 0\n") {
			t.Errorf("%s reads var.microsoft_enabled but is not counted on it", key)
		}
	}
	slices.Sort(gated)
	want := slices.Clone(stagedSweepResources)
	slices.Sort(want)
	if !slices.Equal(gated, want) {
		t.Errorf("blocks switched by microsoft_enabled = %v, want %v", gated, want)
	}
	for _, key := range stagedSweepResources {
		if strings.Contains(blocks[key], "aws_iam") || strings.Contains(blocks[key], "kms") || strings.Contains(blocks[key], "secretsmanager") {
			t.Errorf("%s adds a grant; the staged sweep must reuse moose-email's role", key)
		}
	}
	v := blocks[`variable "microsoft_enabled" {`]
	if !strings.Contains(v, "default     = false") {
		t.Errorf("microsoft_enabled must default to false:\n%s", v)
	}
}

// Both functions carry the Microsoft switch, or one server hides accounts the
// other shows, and only moose-email carries the Proton one. The values are
// checked in tests/provider_switches.tftest.hcl.
func TestProviderSwitchesReachTheFunctions(t *testing.T) {
	blocks := tfBlocks(t)
	for _, tc := range []struct {
		module, merged string
		want           bool
	}{
		{"email", "microsoft_switch_env", true},
		{"calendar", "microsoft_switch_env", true},
		{"email", "proton_switch_env", true},
		{"calendar", "proton_switch_env", false},
	} {
		body := blocks[`module "`+tc.module+`" {`]
		if got := strings.Contains(body, "\n    local."+tc.merged+",\n"); got != tc.want {
			t.Errorf("module %s merges local.%s = %v, want %v", tc.module, tc.merged, got, tc.want)
		}
	}
}

// The schedule targets moose-email, the role that already holds the data key
// and the Microsoft secret, and the sweeper role gains neither.
func TestStagedSweepTargetsTheEmailFunction(t *testing.T) {
	blocks := tfBlocks(t)
	if !strings.Contains(blocks["aws_cloudwatch_event_target.email_staged_sweep"], "arn  = module.email.function_arn") {
		t.Error("the staged-sweep schedule does not target moose-email")
	}
	if !strings.Contains(blocks["aws_lambda_permission.email_staged_sweep"], "function_name = module.email.function_name") {
		t.Error("the staged-sweep permission is not on moose-email")
	}
	sweeper := blocks["data.aws_iam_policy_document.sweeper"]
	if sweeper == "" {
		t.Fatal("sweeper policy document not found")
	}
	for _, s := range []string{"microsoft_oauth", "aws_kms_key.data", "kms:Decrypt"} {
		if strings.Contains(sweeper, s) {
			t.Errorf("the sweeper policy names %s", s)
		}
	}
	for key, metric := range map[string]string{
		"aws_cloudwatch_metric_alarm.staged_sends_account_unavailable": "StagedSendsAccountUnavailable",
		"aws_cloudwatch_metric_alarm.staged_sends_errors":              "StagedSendsErrors",
	} {
		if !strings.Contains(blocks[key], `metric_name         = "`+metric+`"`) {
			t.Errorf("%s does not watch %s", key, metric)
		}
	}
	invoke := blocks["aws_lambda_function_event_invoke_config.email_staged_sweep"]
	if !strings.Contains(invoke, "maximum_retry_attempts       = 0") || !strings.Contains(invoke, "maximum_event_age_in_seconds = 60\n") {
		t.Error("the scheduled sweep must not be retried and must expire within 60 seconds")
	}
	for _, key := range []string{"staged_sends_account_unavailable", "staged_sends_errors", "staged_sweep_silent"} {
		if !strings.Contains(blocks["aws_cloudwatch_metric_alarm."+key], "dimensions          = { FunctionName = module.email.function_name }") {
			t.Errorf("%s does not filter on FunctionName", key)
		}
	}
	target := blocks["aws_cloudwatch_event_target.email_staged_sweep"]
	for _, s := range []string{"retry_policy {", "maximum_retry_attempts       = 0", "maximum_event_age_in_seconds = 60"} {
		if !strings.Contains(target, s) {
			t.Errorf("the staged-sweep target lacks %q", s)
		}
	}
	silent := blocks["aws_cloudwatch_metric_alarm.staged_sweep_silent"]
	for _, s := range []string{`metric_name         = "StagedSweepRuns"`, `statistic           = "Sum"`, "period              = 900", "evaluation_periods  = 2", `comparison_operator = "LessThanThreshold"`, "threshold           = 1", `treat_missing_data  = "breaching"`} {
		if !strings.Contains(silent, s) {
			t.Errorf("staged_sweep_silent lacks %q", s)
		}
	}
	// Only one event invoke config may exist per function.
	n := 0
	for key, body := range blocks {
		if strings.HasPrefix(key, "aws_lambda_function_event_invoke_config.") && strings.Contains(body, "module.email.function_name") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d event invoke configs on moose-email, want 1", n)
	}
}
