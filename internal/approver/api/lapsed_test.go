package api

import (
	"errors"
	"fmt"
	"net/http"
	"testing"
)

func TestLapsedIsOnlyNotFoundAndGone(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"404", &Error{Status: http.StatusNotFound}, true},
		{"410", &Error{Status: http.StatusGone}, true},
		{"wrapped 410", fmt.Errorf("status: %w", &Error{Status: http.StatusGone}), true},
		{"409", &Error{Status: http.StatusConflict}, false},
		{"500", &Error{Status: http.StatusInternalServerError}, false},
		{"plain", errors.New("down"), false},
		{"nil", nil, false},
	} {
		if got := Lapsed(tc.err); got != tc.want {
			t.Errorf("%s: Lapsed = %v, want %v", tc.name, got, tc.want)
		}
	}
}
