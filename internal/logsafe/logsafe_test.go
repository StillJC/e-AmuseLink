package logsafe

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestModel(t *testing.T) {
	cases := map[string]string{
		"C08:J:B:A:2004000000": "C08:J:B:A",
		"D10:J:A:B":            "D10:J:A:B",
		"TARO:1234:X:Y":        "unrecognized model",
		"C08:J:B":              "unrecognized model",
		"c08:j:b:a":            "unrecognized model",
		"C08:JJ:B:A":           "unrecognized model",
		"123:J:B:A":            "unrecognized model",
	}
	for in, want := range cases {
		if got := Model(in); got != want {
			t.Errorf("Model(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCall(t *testing.T) {
	if got := Call("gamedata", "gameend"); got != "gamedata.gameend" {
		t.Error(got)
	}
	if got := Call("TARO", "1234"); got != "unrecognized module.unrecognized method" {
		t.Error(got)
	}
	if got := Call("", ""); got != "unrecognized module.unrecognized method" {
		t.Error(got)
	}
}

type codeError struct{ code int }

func (e codeError) Error() string { return "constraint failed for TAROYAMADA 86420" }
func (e codeError) Code() int     { return e.code }

// Errors are described by kind, and by the query they name, never by their text.
func TestError(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{fmt.Errorf("gameend: UpdateCardProfile: %w", codeError{19}), "in UpdateCardProfile: SQLite error 19"},
		{fmt.Errorf("gametop: could not get cardid E0040100CAFE0042 profile: %v", sql.ErrNoRows), "no matching row"},
		{fmt.Errorf("GetUserInfoFromCardId: %w", sql.ErrNoRows), "in GetUserInfoFromCardId: no matching row"},
		{fmt.Errorf("assign: unknown parameters provided {TAROYAMADA 86420}"), "error"},
		{fmt.Errorf("unknown call C39:J:A:A TARO 1234"), "unknown call"},
		// Names that look like hexadecimal or player names are not taken for query names.
		{fmt.Errorf("x: ADDBEEFCAFE: y"), "error"},
		{fmt.Errorf("x: GetTAROYAMADA: y"), "error"},
		{errors.New("TAROYAMADA"), "error"},
	}
	for _, c := range cases {
		got := Error(c.err)
		if got != c.want {
			t.Errorf("Error(%q) = %q, want %q", c.err, got, c.want)
		}
		for _, secret := range []string{"TARO", "86420", "1234", "CAFE"} {
			if strings.Contains(got, secret) {
				t.Errorf("Error(%q) = %q leaks %s", c.err, got, secret)
			}
		}
	}
}

func TestStackDropsArguments(t *testing.T) {
	stack := "goroutine 7 [running]:\nmain.handle(0xc000123456, 0x56d2)\n\t/src/main.go:12 +0x45\npanic({0x6a1b20, 0xc0001})\n"
	got := Stack([]byte(stack))
	want := "goroutine 7 [running]:\nmain.handle(...)\n\t/src/main.go:12\npanic(...)"
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}
