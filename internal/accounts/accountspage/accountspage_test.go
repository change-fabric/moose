package accountspage

import "testing"

func TestURLAndAt(t *testing.T) {
	if got := URL(""); got != "" {
		t.Fatalf("URL(\"\") = %q", got)
	}
	u := URL("https://moose.example.org/")
	if u != "https://moose.example.org/connect/google" {
		t.Fatalf("URL = %q", u)
	}
	if got := At(u); got != "at https://moose.example.org/connect/google" {
		t.Fatalf("At = %q", got)
	}
	if got := At(""); got != "on the moose accounts page" {
		t.Fatalf("At(\"\") = %q", got)
	}
}
