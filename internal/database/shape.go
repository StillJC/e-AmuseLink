package database

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
)

// A table's structure, in the terms that decide whether eamold's queries and constraints behave as designed.
//
// Most of it comes from SQLite's own description of the table (pragma table_list, table_xinfo, index_list,
// index_xinfo, foreign_key_list), so the SQL text's formatting, identifier quoting and the names SQLite or a schema
// tool gives indexes do not matter, and a database made by Atlas from the same schema files compares equal. A
// UNIQUE constraint and a unique index on the same columns compare equal too: they enforce the same rule.
//
// The rest SQLite keeps only in the CREATE text: CHECK constraints, ON CONFLICT clauses, column collations,
// generated column expressions, deferrable foreign keys, and the WHERE clause and expressions of an index. Those are
// read from the text after reducing it to tokens (sqlTokens), which removes formatting, comments, quoting and letter
// case but keeps every token of meaning; this is not a SQL parser, only enough to find those clauses.
type shape struct {
	table         string   // "table rowid=1 strict=0" from pragma table_list
	columns       []string // "name TYPE notnull=1 default=0 pk=1 hidden=0" in column order
	primary       string   // the primary key's index, if it has one: its column order, sort direction and collation
	unique        []string // UNIQUE constraints and unique indexes, as their index keys, sorted
	indexes       []string // other indexes, by index key, sorted
	foreignKeys   []string // sorted
	clauses       []string // the text-only constraints described above, sorted
	autoincrement bool
}

const maxDifferences = 20

func shapeOfSQL(schema string) (map[string]shape, error) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1) // every connection to :memory: is a separate database

	if _, err := db.Exec(schema); err != nil {
		return nil, err
	}
	return shapeOf(context.Background(), db)
}

func shapeOf(ctx context.Context, db querier) (map[string]shape, error) {
	type object struct{ kind, name, sql string }
	rows, err := db.QueryContext(ctx,
		"SELECT type, name, COALESCE(sql, '') FROM sqlite_master WHERE name NOT LIKE 'sqlite\\_%' ESCAPE '\\' ORDER BY name")
	if err != nil {
		return nil, err
	}
	var objects []object
	indexSQL := map[string]string{}
	for rows.Next() {
		var o object
		if err := rows.Scan(&o.kind, &o.name, &o.sql); err != nil {
			rows.Close()
			return nil, err
		}
		objects = append(objects, o)
		if o.kind == "index" {
			indexSQL[o.name] = o.sql
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	shapes := map[string]shape{}
	for _, o := range objects {
		switch o.kind {
		case "table":
			sh, err := tableShape(ctx, db, o.name, indexSQL)
			if err != nil {
				return nil, fmt.Errorf("table %s: %w", o.name, err)
			}
			tokens := sqlTokens(o.sql)
			sh.clauses = tableClauses(tokens)
			for _, t := range tokens {
				if t == "autoincrement" {
					sh.autoincrement = true
				}
			}
			shapes[o.name] = sh
		case "index":
			// Read through the owning table's index_list.
		default:
			// eamold's schemas have no views or triggers; one present is recorded as a difference.
			shapes[o.kind+" "+o.name] = shape{}
		}
	}
	return shapes, nil
}

func tableShape(ctx context.Context, db querier, table string, indexSQL map[string]string) (shape, error) {
	var sh shape

	var kind string
	var withoutRowid, strict int
	if err := db.QueryRowContext(ctx,
		"SELECT type, wr, strict FROM pragma_table_list(?) WHERE schema = 'main'", table).Scan(&kind, &withoutRowid, &strict); err != nil {
		return sh, err
	}
	sh.table = fmt.Sprintf("%s without_rowid=%d strict=%d", kind, withoutRowid, strict)

	rows, err := db.QueryContext(ctx,
		"SELECT name, type, \"notnull\", dflt_value, pk, hidden FROM pragma_table_xinfo(?) ORDER BY cid", table)
	if err != nil {
		return sh, err
	}
	for rows.Next() {
		var name, typ string
		var notnull, pk, hidden int
		var dflt sql.NullString
		if err := rows.Scan(&name, &typ, &notnull, &dflt, &pk, &hidden); err != nil {
			rows.Close()
			return sh, err
		}
		sh.columns = append(sh.columns, fmt.Sprintf("%s %s notnull=%d default=%s pk=%d hidden=%d",
			strings.ToLower(name), normalizeType(typ), notnull, normalizeDefault(dflt), pk, hidden))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return sh, err
	}

	type index struct {
		name    string
		unique  bool
		origin  string
		partial bool
	}
	var indexes []index
	rows, err = db.QueryContext(ctx, "SELECT name, \"unique\", origin, partial FROM pragma_index_list(?)", table)
	if err != nil {
		return sh, err
	}
	for rows.Next() {
		var ix index
		if err := rows.Scan(&ix.name, &ix.unique, &ix.origin, &ix.partial); err != nil {
			rows.Close()
			return sh, err
		}
		indexes = append(indexes, ix)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return sh, err
	}

	for _, ix := range indexes {
		key, hasExpression, err := indexKey(ctx, db, ix.name)
		if err != nil {
			return sh, err
		}
		if ix.partial || hasExpression {
			// The expressions and WHERE clause are only in the index's SQL.
			key += " " + indexDefinition(sqlTokens(indexSQL[ix.name]))
		}
		switch {
		case ix.origin == "pk":
			sh.primary = key
		case ix.unique:
			sh.unique = append(sh.unique, key)
		default:
			sh.indexes = append(sh.indexes, key)
		}
	}
	sort.Strings(sh.unique)
	sort.Strings(sh.indexes)

	rows, err = db.QueryContext(ctx, "SELECT id, \"table\", \"from\", COALESCE(\"to\", ''), on_update, on_delete, \"match\" "+
		"FROM pragma_foreign_key_list(?) ORDER BY id, seq", table)
	if err != nil {
		return sh, err
	}
	fks := map[int]*[5]string{}
	var ids []int
	for rows.Next() {
		var id int
		var parent, from, to, onUpdate, onDelete, match string
		if err := rows.Scan(&id, &parent, &from, &to, &onUpdate, &onDelete, &match); err != nil {
			rows.Close()
			return sh, err
		}
		fk, ok := fks[id]
		if !ok {
			fk = &[5]string{strings.ToLower(parent), "", "", "on update " + onUpdate + " on delete " + onDelete, "match " + match}
			fks[id] = fk
			ids = append(ids, id)
		}
		fk[1] += strings.ToLower(from) + ","
		fk[2] += strings.ToLower(to) + ","
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return sh, err
	}
	for _, id := range ids {
		fk := fks[id]
		sh.foreignKeys = append(sh.foreignKeys, fmt.Sprintf("(%s) references %s(%s) %s %s",
			strings.TrimSuffix(fk[1], ","), fk[0], strings.TrimSuffix(fk[2], ","), fk[3], fk[4]))
	}
	sort.Strings(sh.foreignKeys)
	return sh, nil
}

// indexKey describes an index's key columns in order, each with its sort direction and collation when not the
// default, and reports whether any key is an expression.
func indexKey(ctx context.Context, db querier, index string) (string, bool, error) {
	rows, err := db.QueryContext(ctx,
		"SELECT COALESCE(name, ''), cid, \"desc\", COALESCE(coll, ''), key FROM pragma_index_xinfo(?) ORDER BY seqno", index)
	if err != nil {
		return "", false, err
	}
	defer rows.Close()
	var cols []string
	expression := false
	for rows.Next() {
		var name, coll string
		var cid, desc, key int
		if err := rows.Scan(&name, &cid, &desc, &coll, &key); err != nil {
			return "", false, err
		}
		if key == 0 {
			continue // the rowid or remaining primary key columns an index row carries
		}
		c := strings.ToLower(name)
		if cid == -2 {
			c = "<expr>"
			expression = true
		}
		if coll != "" && !strings.EqualFold(coll, "BINARY") {
			c += " collate " + strings.ToLower(coll)
		}
		if desc != 0 {
			c += " desc"
		}
		cols = append(cols, c)
	}
	return "(" + strings.Join(cols, ",") + ")", expression, rows.Err()
}

func normalizeType(t string) string {
	return strings.ToUpper(strings.Join(strings.Fields(t), ""))
}

func normalizeDefault(d sql.NullString) string {
	if !d.Valid {
		return "none"
	}
	v := strings.TrimSpace(d.String)
	for len(v) >= 2 && v[0] == '(' && v[len(v)-1] == ')' {
		v = strings.TrimSpace(v[1 : len(v)-1])
	}
	return v
}

// sqlTokens splits SQL into tokens: words and quoted identifiers in lower case without their quotes, string literals
// as written, numbers, and punctuation, with whitespace and comments dropped.
func sqlTokens(s string) []string {
	var tokens []string
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f':
			i++
		case c == '-' && i+1 < len(s) && s[i+1] == '-':
			for i < len(s) && s[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < len(s) && s[i+1] == '*':
			end := strings.Index(s[i+2:], "*/")
			if end < 0 {
				i = len(s)
			} else {
				i += end + 4
			}
		case c == '\'':
			j := i + 1
			for j < len(s) {
				if s[j] == '\'' {
					if j+1 < len(s) && s[j+1] == '\'' {
						j += 2
						continue
					}
					break
				}
				j++
			}
			tokens = append(tokens, s[i:min(j+1, len(s))])
			i = j + 1
		case c == '"' || c == '`' || c == '[':
			closer := c
			if c == '[' {
				closer = ']'
			}
			j := i + 1
			var b strings.Builder
			for j < len(s) {
				if s[j] == closer {
					if closer != ']' && j+1 < len(s) && s[j+1] == closer {
						b.WriteByte(closer)
						j += 2
						continue
					}
					break
				}
				b.WriteByte(s[j])
				j++
			}
			tokens = append(tokens, strings.ToLower(b.String()))
			i = j + 1
		case isWordByte(c):
			j := i
			for j < len(s) && isWordByte(s[j]) {
				j++
			}
			tokens = append(tokens, strings.ToLower(s[i:j]))
			i = j
		default:
			if i+1 < len(s) {
				switch s[i : i+2] {
				case "<=", ">=", "!=", "<>", "==", "||", "<<", ">>":
					tokens = append(tokens, s[i:i+2])
					i += 2
					continue
				}
			}
			tokens = append(tokens, s[i:i+1])
			i++
		}
	}
	return tokens
}

func isWordByte(c byte) bool {
	return c == '_' || c == '$' || c == '.' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

// tableClauses finds, in the tokens of a CREATE TABLE statement, the constraints SQLite's pragmas do not describe:
// CHECK constraints, ON CONFLICT clauses, column collations, generated column expressions and deferrable foreign
// keys. Each is returned as text naming its column or table constraint.
func tableClauses(tokens []string) []string {
	// The column definitions and table constraints are the comma-separated items of the first parenthesis.
	start := -1
	for i, t := range tokens {
		if t == "(" {
			start = i + 1
			break
		}
	}
	if start < 0 {
		return nil
	}
	var items [][]string
	depth, from := 0, start
	for i := start; i < len(tokens); i++ {
		switch tokens[i] {
		case "(":
			depth++
		case ")":
			if depth == 0 {
				items = append(items, tokens[from:i])
				i = len(tokens)
				continue
			}
			depth--
		case ",":
			if depth == 0 {
				items = append(items, tokens[from:i])
				from = i + 1
			}
		}
	}

	var out []string
	for _, item := range items {
		if len(item) == 0 {
			continue
		}
		owner := "column " + item[0]
		rest := item[1:]
		switch item[0] {
		case "constraint", "primary", "unique", "check", "foreign":
			owner, rest = "table", item
		}
		out = append(out, itemClauses(owner, rest)...)
	}
	sort.Strings(out)
	return out
}

// itemClauses scans one column definition or table constraint at its top level.
func itemClauses(owner string, tokens []string) []string {
	var out []string
	constraint := "" // the constraint an ON CONFLICT clause belongs to
	for i := 0; i < len(tokens); i++ {
		t := tokens[i]
		next := func(k int) string {
			if i+k < len(tokens) {
				return tokens[i+k]
			}
			return ""
		}
		switch t {
		case "(":
			i = skipParen(tokens, i) // types, defaults and expressions are taken whole below or not needed
		case "constraint":
			i++ // a constraint's name does not change what it does
		case "primary", "unique", "null":
			constraint = t
			if t == "primary" || t == "unique" {
				// A table constraint's columns say which constraint it is.
				if j := i + 1 + boolToInt(next(1) == "key"); j < len(tokens) && tokens[j] == "(" {
					end := skipParen(tokens, j)
					constraint = t + " " + strings.Join(tokens[j:end+1], " ")
				}
			}
		case "not":
			if next(1) == "null" {
				constraint = "not null"
				i++
			} else if next(1) == "deferrable" {
				out = append(out, owner+": "+strings.Join(tokens[i:], " "))
				return out
			}
		case "deferrable":
			out = append(out, owner+": "+strings.Join(tokens[i:], " "))
			return out
		case "on":
			if next(1) == "conflict" && next(2) != "" {
				out = append(out, fmt.Sprintf("%s: %s on conflict %s", owner, constraint, next(2)))
				i += 2
			}
		case "collate":
			if c := next(1); c != "" && c != "binary" {
				out = append(out, owner+": collate "+c)
			}
			i++
		case "check":
			if next(1) == "(" {
				end := skipParen(tokens, i+1)
				out = append(out, owner+": check "+strings.Join(tokens[i+1:end+1], " "))
				i = end
			}
		case "as":
			if next(1) == "(" {
				end := skipParen(tokens, i+1)
				storage := "virtual"
				if end+1 < len(tokens) && (tokens[end+1] == "stored" || tokens[end+1] == "virtual") {
					storage = tokens[end+1]
				}
				out = append(out, owner+": generated "+strings.Join(tokens[i+1:end+1], " ")+" "+storage)
				i = end
			}
		}
	}
	return out
}

// skipParen returns the index of the parenthesis closing the one at open.
func skipParen(tokens []string, open int) int {
	depth := 0
	for i := open; i < len(tokens); i++ {
		switch tokens[i] {
		case "(":
			depth++
		case ")":
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return len(tokens) - 1
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// indexDefinition is the part of a CREATE INDEX statement after the table name: the key columns or expressions and
// any WHERE clause.
func indexDefinition(tokens []string) string {
	for i, t := range tokens {
		if t == "on" && i+2 < len(tokens) {
			return strings.Join(tokens[i+2:], " ")
		}
	}
	return strings.Join(tokens, " ")
}

// diff lists how got differs from want, at most maxDifferences entries.
func diff(want, got map[string]shape) []string {
	var out []string
	add := func(format string, args ...any) {
		if len(out) < maxDifferences {
			out = append(out, fmt.Sprintf(format, args...))
		}
	}

	names := map[string]bool{}
	for n := range want {
		names[n] = true
	}
	for n := range got {
		names[n] = true
	}
	sorted := make([]string, 0, len(names))
	for n := range names {
		sorted = append(sorted, n)
	}
	sort.Strings(sorted)

	compare := func(table, what string, w, g []string) {
		if strings.Join(w, "|") != strings.Join(g, "|") {
			add("table %s %s differ: want [%s], have [%s]", table, what, strings.Join(w, "; "), strings.Join(g, "; "))
		}
	}
	for _, n := range sorted {
		w, inWant := want[n]
		g, inGot := got[n]
		label := n // views and triggers are keyed with their kind
		if !strings.Contains(n, " ") {
			label = "table " + n
		}
		switch {
		case !inGot:
			add("missing %s", label)
		case !inWant:
			add("unexpected %s", label)
		default:
			compare(n, "kind", []string{w.table}, []string{g.table})
			compare(n, "columns", w.columns, g.columns)
			compare(n, "primary keys", []string{w.primary}, []string{g.primary})
			compare(n, "unique constraints", w.unique, g.unique)
			compare(n, "indexes", w.indexes, g.indexes)
			compare(n, "foreign keys", w.foreignKeys, g.foreignKeys)
			compare(n, "constraint clauses", w.clauses, g.clauses)
			if w.autoincrement != g.autoincrement {
				add("table %s AUTOINCREMENT differs", n)
			}
		}
	}
	return out
}
