// Package logsafe gives the fixed text e-AmuseLink logs about game requests. Requests carry card numbers, PINs,
// player names and cabinet identities, and the services' errors can quote any of them, so nothing from a request or
// an error's text is logged as it is: a value is logged only when it has the exact form of a protocol label, and an
// error is described by what kind of failure it was. Nothing here removes data from a string; it decides what may be
// written in the first place.
package logsafe

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strconv"
	"strings"
)

var (
	// Model codes as cabinets send them: a letter and two digits (C07, C08, C38, C39, D09, D10, D39, D40).
	modelCode = regexp.MustCompile(`^[A-Z][0-9]{2}$`)
	// Destination, spec and revision: one letter each.
	modelLetter = regexp.MustCompile(`^[A-Z]$`)
	// Module and method names are lower-case words: gamedata, gameend, pcbtracker, ctou.
	callName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,23}$`)
	// The name of a database query in a service's error: GetScoreRank, AddScore, UpdateCardProfile. Requiring a
	// capital followed by lower-case letters keeps out upper-case hex numbers and player names, which games enter in
	// capitals.
	queryName = regexp.MustCompile(`^(Get|Add|Update|Is|Insert|Set|Delete|Remove)([A-Z][a-z]+)+$`)
)

// Model returns the model, destination, spec and revision of a model string such as "C08:J:B:A:2004000000", or a
// placeholder when they are not in that form. Anything after the fourth field is left out.
func Model(model string) string {
	f := strings.SplitN(model, ":", 5)
	if len(f) < 4 || !modelCode.MatchString(f[0]) || !modelLetter.MatchString(f[1]) ||
		!modelLetter.MatchString(f[2]) || !modelLetter.MatchString(f[3]) {
		return "unrecognized model"
	}
	return strings.Join(f[:4], ":")
}

// Call returns "module.method" when both are protocol names, or a placeholder for the one that is not.
func Call(module, method string) string {
	return name(module, "unrecognized module") + "." + name(method, "unrecognized method")
}

func name(s, placeholder string) string {
	if callName.MatchString(s) {
		return s
	}
	return placeholder
}

// The interface of modernc.org/sqlite's errors.
type sqliteError interface{ Code() int }

// Error describes err without its text: the database query it names, if it names one in the services' usual
// "stage: Query: cause" form, and what kind of failure it was.
func Error(err error) string {
	if err == nil {
		return "no error"
	}
	kind := "error"
	var se sqliteError
	switch {
	case errors.Is(err, sql.ErrNoRows):
		kind = "no matching row"
	case errors.Is(err, context.DeadlineExceeded):
		kind = "timed out"
	case errors.Is(err, context.Canceled):
		kind = "canceled"
	case errors.As(err, &se):
		kind = "SQLite error " + strconv.Itoa(se.Code())
	case strings.Contains(err.Error(), "sql: no rows in result set"):
		// Services format their errors with %v, which keeps the text but not the error itself.
		kind = "no matching row"
	case strings.Contains(err.Error(), "unknown call"):
		kind = "unknown call"
	}

	segments := strings.SplitN(err.Error(), ": ", 4)
	for _, s := range segments[:min(len(segments), 3)] {
		if queryName.MatchString(s) {
			return "in " + s + ": " + kind
		}
	}
	return kind
}

// Stack returns a goroutine stack trace with the argument values removed, keeping function names and source lines.
// The values are raw machine words that can hold anything a handler was working on.
func Stack(stack []byte) string {
	lines := strings.Split(strings.TrimRight(string(stack), "\n"), "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, "\t") {
			// "\t/path/file.go:123 +0x45": the offset is not data, but is not needed either.
			if j := strings.LastIndex(l, " +0x"); j > 0 {
				lines[i] = l[:j]
			}
			continue
		}
		if strings.HasSuffix(l, ")") {
			if j := strings.LastIndex(l, "("); j > 0 {
				lines[i] = l[:j] + "(...)"
			}
		}
	}
	return strings.Join(lines, "\n")
}
