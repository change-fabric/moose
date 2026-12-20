package selectlink

import (
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	got := Parse("a1, b2,a1,,bad id!,c-3_")
	if strings.Join(got, "|") != "a1|b2|c-3_" {
		t.Errorf("Parse = %v", got)
	}
	var many []string
	for i := 0; i < 40; i++ {
		many = append(many, "id"+strings.Repeat("x", i))
	}
	if n := len(Parse(strings.Join(many, ","))); n != Max {
		t.Errorf("40 ids kept %d, want %d", n, Max)
	}
	if len(Parse("")) != 0 {
		t.Error("empty select is not empty")
	}
}
