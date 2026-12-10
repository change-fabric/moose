package redact

import (
	"strings"
	"testing"
)

type tc struct{ in, want string }

func runPreset(t *testing.T, preset string, cases []tc) {
	t.Helper()
	r, err := New(nil, []string{preset})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		if got := r.Apply(c.in); got != c.want {
			t.Errorf("%s: Apply(%q) = %q, want %q", preset, c.in, got, c.want)
		}
	}
}

func TestEmailPreset(t *testing.T) {
	runPreset(t, "email", []tc{
		{"mail jane.doe+tag@example.co.uk now", "mail [REDACTED] now"},
		{"<a@b.io>", "<[REDACTED]>"},
		{"user@localhost stays", "user@localhost stays"},
		{"@handle and a@b are not addresses", "@handle and a@b are not addresses"},
	})
}

func TestPhonePreset(t *testing.T) {
	runPreset(t, "phone", []tc{
		{"call (212) 555-0123.", "call [REDACTED]."},
		{"call 212-555-0123", "call [REDACTED]"},
		{"call 212.555.0123", "call [REDACTED]"},
		{"call +1 212 555 0123", "call [REDACTED]"},
		{"call 1-800-555-0199", "call [REDACTED]"},
		{"e164 +442079460958", "e164 [REDACTED]"},
		{"version 1.2.3.4", "version 1.2.3.4"},
		{"ip 192.168.100.200", "ip 192.168.100.200"},
		{"bare 2125550123", "bare 2125550123"},
		{"date 2024-01-15", "date 2024-01-15"},
		{"area 123-555-0123 is invalid", "area 123-555-0123 is invalid"},
		{"v2.125.555.0123", "v2.125.555.0123"},
	})
}

func TestSSNPreset(t *testing.T) {
	runPreset(t, "us_ssn", []tc{
		{"ssn 123-45-6789", "ssn [REDACTED]"},
		{"date 2024-01-15", "date 2024-01-15"},
		{"date 12-25-2024", "date 12-25-2024"},
		{"undashed 123456789", "undashed 123456789"},
		{"never issued 000-12-3456 666-12-3456 912-12-3456", "never issued 000-12-3456 666-12-3456 912-12-3456"},
		{"part 9123-45-6789-1", "part 9123-45-6789-1"},
	})
}

func TestCreditCardPreset(t *testing.T) {
	runPreset(t, "credit_card", []tc{
		{"visa 4111111111111111", "visa [REDACTED]"},
		{"visa 4111 1111 1111 1111.", "visa [REDACTED]."},
		{"amex 3782-822463-10005", "amex [REDACTED]"},
		{"order 4111111111111112", "order 4111111111111112"},
		{"order 1234-5678-9012-3456", "order 1234-5678-9012-3456"},
		{"short 411111111111", "short 411111111111"},
		{"too long 41111111111111111111111", "too long 41111111111111111111111"},
		{"card 4111111111111111 2024", "card [REDACTED] 2024"},
		{"exp 12 2028 card 4111 1111 1111 1111", "exp 12 2028 card [REDACTED]"},
		{"qty 7 4111111111111111", "qty 7 [REDACTED]"},
		{"two 4111111111111111 5500000000000004", "two [REDACTED] [REDACTED]"},
		{"card -4111111111111111", "card -[REDACTED]"},
		{"4111111111111111-", "[REDACTED]-"},
		{"6 4111 1111 1111 1111", "6 [REDACTED]"},
		{"diners 3056-930902-5904", "diners [REDACTED]"},
		{"x4111111111111111", "x4111111111111111"},
		{"4111111111111111y", "4111111111111111y"},
		{"v2 4111 1111 1111 1111", "v2 [REDACTED]"},
		{"v4111 1111 1111 1111", "v4111 1111 1111 1111"},
		{"4111 1111 1111 1111x", "4111 1111 1111 1111x"},
		{"5500 0000 0000 0004 4111 1111 1111 1111", "[REDACTED] [REDACTED]"},
	})
}

func TestUnknownPresetIsAnError(t *testing.T) {
	_, err := New(nil, []string{"email", "address"})
	if err == nil || !strings.Contains(err.Error(), `unknown redaction preset "address"`) {
		t.Fatalf("err = %v", err)
	}
}

func TestPresetsAndPatternsCompose(t *testing.T) {
	r, err := New([]string{`AKIA[0-9A-Z]{16}`}, []string{"email", "credit_card"})
	if err != nil {
		t.Fatal(err)
	}
	in := "key AKIAABCDEFGHIJKLMNOP from ops@example.com card 4111111111111111"
	want := "key [REDACTED] from [REDACTED] card [REDACTED]"
	if got := r.Apply(in); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// TestPresetsRunBeforePatterns uses a pattern that eats the address's
// domain. Run first, the email preset sees the whole address and leaves one
// marker; run after the pattern, it would find no address at all.
func TestPresetsRunBeforePatterns(t *testing.T) {
	r, err := New([]string{`example\.com`}, []string{"email"})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := r.Apply("ops@example.com"), "[REDACTED]"; got != want {
		t.Fatalf("got %q, want %q (patterns ran before presets)", got, want)
	}
}

func TestNoPresetsChangesNothing(t *testing.T) {
	r, err := New(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	in := "a@b.io 212-555-0123 123-45-6789 4111111111111111"
	if got := r.Apply(in); got != in {
		t.Fatalf("got %q", got)
	}
}

// TestCardOverlapRedactsUnion: when a second Luhn-valid window starts
// inside the first, the union is redacted; otherwise only the first.
func TestCardOverlapRedactsUnion(t *testing.T) {
	r, err := New(nil, []string{"credit_card"})
	if err != nil {
		t.Fatal(err)
	}
	// 1111 1111 1111 4111 passes Luhn, so the windows overlap.
	if !luhnDigits("1111111111114111") {
		t.Fatal("fixture: second window should pass Luhn")
	}
	if got := r.Apply("pay 4111 1111 1111 1111 4111 now"); got != "pay [REDACTED] now" {
		t.Fatalf("overlap: got %q", got)
	}
	// 1111 1111 1111 1234 fails Luhn: only the first card goes.
	if luhnDigits("1111111111111234") {
		t.Fatal("fixture: second window should fail Luhn")
	}
	if got := r.Apply("pay 4111 1111 1111 1111 1234 now"); got != "pay [REDACTED] 1234 now" {
		t.Fatalf("no overlap: got %q", got)
	}
}

// TestCardWorkIsBoundedPerGroup counts candidate checks over 10k
// space-separated 4-digit groups: at most 7 per group.
func TestCardWorkIsBoundedPerGroup(t *testing.T) {
	const groups = 10000
	n := 0
	cardCheck = func() { n++ }
	defer func() { cardCheck = func() {} }()
	r, err := New(nil, []string{"credit_card"})
	if err != nil {
		t.Fatal(err)
	}
	r.Apply(strings.Repeat("1234 ", groups))
	if n == 0 || n > 7*groups {
		t.Fatalf("%d candidate checks for %d groups, want 1..%d", n, groups, 7*groups)
	}
}
