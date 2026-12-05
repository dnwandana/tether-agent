package dbtest

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/dnwandana/tether-agent/internal/db"
)

// tableRef finds a FROM or JOIN of the table messages or sessions, with an optional alias.
var tableRef = regexp.MustCompile(`(?i)\b(?:FROM|JOIN)\s+(messages|sessions)\b(?:\s+(?:AS\s+)?([A-Za-z_][A-Za-z0-9_]*))?`)

// anyRef finds a FROM or JOIN of any table, with an optional alias.
var anyRef = regexp.MustCompile(`(?i)\b(?:FROM|JOIN)\s+([A-Za-z_][A-Za-z0-9_]*)\b(?:\s+(?:AS\s+)?([A-Za-z_][A-Za-z0-9_]*))?`)

// scanLine finds the name of a scan line. Older SQLite versions write "SCAN TABLE name".
var scanLine = regexp.MustCompile(`^SCAN (?:TABLE )?([A-Za-z_][A-Za-z0-9_]*)`)

// sqlKeywords are the words that can follow a table name and are not an alias.
var sqlKeywords = map[string]bool{
	"where": true, "join": true, "left": true, "inner": true, "cross": true,
	"natural": true, "on": true, "using": true, "order": true, "group": true,
	"limit": true, "window": true, "union": true, "and": true, "or": true,
}

// AssertNoScan runs EXPLAIN QUERY PLAN on query with args and reports each full scan of the
// table messages or sessions that uses no index.
//
// It builds an alias map from the query text: each FROM or JOIN of messages or sessions maps
// its alias to the table, and each table name maps to itself. A scan line is a line that starts
// with "SCAN <name>" where the name maps to messages or sessions. A scan line that holds
// USING INDEX, USING COVERING INDEX, or USING PRIMARY KEY is not a scan. Other lines are
// ignored: subqueries, co-routines, searches, and scans of other tables or of a CTE. A scan
// line whose name is in exceptions does not fail.
//
// A query that does not compile stops the test.
func AssertNoScan(tb testing.TB, d *db.DB, query string, args []any, exceptions ...string) {
	tb.Helper()
	lines, err := planLines(d, query, args)
	if err != nil {
		tb.Fatalf("explain query plan: %v\nquery: %s", err, query)
		return
	}
	aliases := map[string]string{"messages": "messages", "sessions": "sessions"}
	for _, m := range tableRef.FindAllStringSubmatch(query, -1) {
		table := strings.ToLower(m[1])
		if alias := m[2]; alias != "" && !sqlKeywords[strings.ToLower(alias)] {
			aliases[alias] = table
		}
	}
	// The plan names a table by its alias. When one alias names messages or sessions in one
	// clause and another table in another clause, a scan line cannot show which table it is.
	others := map[string]string{}
	for _, m := range anyRef.FindAllStringSubmatch(query, -1) {
		table := strings.ToLower(m[1])
		if alias := m[2]; alias != "" && !sqlKeywords[strings.ToLower(alias)] && table != aliases[alias] {
			others[alias] = table
		}
	}
	allowed := map[string]bool{}
	for _, e := range exceptions {
		allowed[e] = true
	}
	for _, line := range lines {
		m := scanLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		name := m[1]
		table, ok := aliases[name]
		if !ok || allowed[name] {
			continue
		}
		if strings.Contains(line, "USING INDEX") || strings.Contains(line, "USING COVERING INDEX") ||
			strings.Contains(line, "USING PRIMARY KEY") {
			continue
		}
		if other, ok := others[name]; ok && aliases[name] != name {
			tb.Errorf("query plan scans alias %s, which names both %s and %s, so the check cannot "+
				"find the table. Give the tables different aliases: %s\nquery: %s", name, table, other, line, query)
			continue
		}
		tb.Errorf("query plan scans table %s (alias %s) with no index: %s\nquery: %s\nplan:\n%s",
			table, name, line, query, strings.Join(lines, "\n"))
	}
}

// planLines returns the detail column of EXPLAIN QUERY PLAN. It closes the rows before it
// returns, because the pool has one connection.
func planLines(d *db.DB, query string, args []any) ([]string, error) {
	rows, err := d.QueryContext(context.Background(), "EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			return nil, err
		}
		lines = append(lines, detail)
	}
	return lines, rows.Err()
}
