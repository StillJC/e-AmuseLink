package models

import "strings"

// A model string as games send it in a call's "model" attribute: model, destination, specification and revision
// separated by colons, for example "D40:J:A:A:2004082500", where a fifth field may follow.
type ModelString string

// The fields, or nil when there are fewer than four.
func (m ModelString) fields() []string {
	f := strings.Split(string(m), ":")
	if len(f) < 4 {
		return nil
	}
	return f
}

func (m ModelString) field(i int) string {
	f := m.fields()
	if f == nil {
		return ""
	}
	return f[i]
}

// Valid reports whether the model string has the four fields the accessors read.
func (m ModelString) Valid() bool {
	return m.fields() != nil
}

func (m ModelString) Model() string {
	return m.field(0)
}

func (m ModelString) Dest() string {
	return m.field(1)
}

func (m ModelString) Spec() string {
	return m.field(2)
}

func (m ModelString) Rev() string {
	return m.field(3)
}
