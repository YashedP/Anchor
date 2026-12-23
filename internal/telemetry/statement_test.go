//nolint:testpackage // The parser and the otelsql hooks are private.
package telemetry

import (
	"context"
	"strings"
	"testing"

	"github.com/XSAM/otelsql"
	"go.opentelemetry.io/otel/attribute"
)

func TestStatementSpanName(t *testing.T) {
	t.Parallel()

	const (
		execName  = string(otelsql.MethodConnExec)
		longTable = "a_table_name_that_is_longer_than_the_sixty_three_bytes_postgres_keeps"
	)

	tests := map[string]struct{ query, want string }{
		"select":                       {"SELECT id FROM jobs WHERE id = $1", "SELECT jobs"},
		"insert":                       {"INSERT INTO deliveries (id) VALUES (?)", "INSERT deliveries"},
		"insert without a space":       {"INSERT INTO deliveries(id) VALUES (?)", "INSERT deliveries"},
		"update":                       {"UPDATE boards SET a = 1", "UPDATE boards"},
		"delete":                       {"DELETE FROM sessions WHERE id = ?", "DELETE sessions"},
		"lower case":                   {"select id from jobs", "SELECT jobs"},
		"mixed case":                   {"SeLeCt id FrOm Jobs", "SELECT jobs"},
		"multi-line":                   {"\n\t\tSELECT id,\n\t\t\tname\n\t\tFROM\n\t\t\tjobs\n\t\tWHERE id = ?", "SELECT jobs"},
		"trailing semicolon":           {"SELECT id FROM jobs;", "SELECT jobs"},
		"line comment":                 {"-- FROM secrets\nSELECT id FROM jobs", "SELECT jobs"},
		"block comments":               {"/* a */ /* FROM b */ SELECT /* FROM c */ id FROM /* d */ jobs", "SELECT jobs"},
		"only a comment":               {"-- nothing", execName},
		"join":                         {"SELECT j.id FROM jobs j JOIN boards b ON b.id = j.board_id", "SELECT jobs"},
		"comma join":                   {"SELECT 1 FROM jobs, boards", "SELECT jobs"},
		"on conflict":                  {"INSERT INTO jobs (id) VALUES ($1) ON CONFLICT (id) DO UPDATE SET a = 1", "INSERT jobs"},
		"insert select":                {"INSERT INTO archive (id) SELECT id FROM jobs", "INSERT archive"},
		"sqlite insert or replace":     {"INSERT OR REPLACE INTO jobs VALUES (1)", "INSERT jobs"},
		"sqlite update or ignore":      {"UPDATE OR IGNORE jobs SET a = 1", "UPDATE jobs"},
		"replace":                      {"REPLACE INTO jobs VALUES (1)", "REPLACE jobs"},
		"merge":                        {"MERGE INTO jobs USING s ON true WHEN MATCHED THEN DELETE", "MERGE jobs"},
		"update only":                  {"UPDATE ONLY boards SET a = 1", "UPDATE boards"},
		"delete from only":             {"DELETE FROM ONLY boards", "DELETE boards"},
		"select from only":             {"SELECT 1 FROM ONLY boards", "SELECT boards"},
		"qualified":                    {"SELECT 1 FROM public.jobs", "SELECT jobs"},
		"quoted and qualified":         {`SELECT 1 FROM "public"."jobs"`, "SELECT jobs"},
		"quoted keeps case":            {`UPDATE "Jobs" SET a = 1`, "UPDATE Jobs"},
		"backticks":                    {"DELETE FROM `jobs`", "DELETE jobs"},
		"cte update":                   {"WITH due AS (SELECT id FROM jobs) UPDATE boards SET a = 1", "UPDATE boards"},
		"cte insert":                   {"WITH a(x, y) AS (SELECT 1), b AS MATERIALIZED (SELECT 2) INSERT INTO t SELECT * FROM a", "INSERT t"},
		"cte delete":                   {"with x as (select ')' from y) delete from t", "DELETE t"},
		"cte select from a table":      {"WITH x AS (SELECT 1 FROM a) SELECT * FROM jobs JOIN x ON true", "SELECT jobs"},
		"cte select from the cte":      {"WITH Due AS (SELECT 1 FROM a) SELECT * FROM due", "SELECT"},
		"cte recursive":                {"WITH RECURSIVE tree AS (SELECT 1 UNION SELECT 2 FROM tree) SELECT * FROM tree", "SELECT"},
		"cte called update":            {"WITH update AS (SELECT 1) DELETE FROM jobs", "DELETE jobs"},
		"cte never closed":             {"WITH x AS (SELECT 1", "WITH"},
		"nine ctes":                    {"WITH a AS (S), b AS (S), c AS (S), d AS (S), e AS (S), f AS (S), g AS (S), h AS (S), i AS (S) SELECT 1 FROM i", "SELECT"},
		"subquery in the select list":  {"SELECT (SELECT count(*) FROM a), b FROM jobs", "SELECT jobs"},
		"from inside a function":       {"SELECT EXTRACT(EPOCH FROM created_at) FROM jobs", "SELECT jobs"},
		"is distinct from":             {"SELECT a IS DISTINCT FROM b FROM jobs", "SELECT jobs"},
		"derived table":                {"SELECT * FROM (SELECT 1 FROM jobs) x", "SELECT"},
		"parenthesised union":          {"(SELECT 1 FROM jobs) UNION (SELECT 1 FROM boards)", "SELECT jobs"},
		"parenthesised without table":  {"(SELECT 1) UNION (SELECT 1 FROM boards)", "SELECT"},
		"exists":                       {"SELECT EXISTS (SELECT 1 FROM jobs WHERE id = $1)", "SELECT"},
		"no table":                     {"SELECT 1", "SELECT"},
		"parameter":                    {"SELECT ?", "SELECT"},
		"set":                          {"SET LOCAL lock_timeout = '5s'", "SET"},
		"begin":                        {"BEGIN", "BEGIN"},
		"pragma":                       {"PRAGMA foreign_keys = ON", "PRAGMA"},
		"advisory lock":                {"SELECT pg_advisory_xact_lock($1)", "SELECT"},
		"advisory lock from":           {"SELECT * FROM pg_try_advisory_lock(42)", "SELECT"},
		"pg function":                  {"SELECT pg_size_pretty(pg_database_size('app'))", "SELECT"},
		"qualified function":           {"SELECT * FROM pg_catalog.pg_ls_dir('/')", "SELECT"},
		"pg view":                      {"SELECT 1 FROM pg_stat_activity", "SELECT pg_stat_activity"},
		"second statement":             {"SELECT 1; SELECT 2 FROM jobs", "SELECT"},
		"from in a literal":            {"SELECT 'x FROM secret' , a FROM jobs", "SELECT jobs"},
		"doubled quote":                {"SELECT 'it''s FROM secret' FROM jobs", "SELECT jobs"},
		"escape string":                {`SELECT E'\' FROM secret' FROM jobs`, "SELECT jobs"},
		"dollar quotes":                {"SELECT $$ FROM secret $$, $t$ FROM b $$ $t$, $1 FROM jobs", "SELECT jobs"},
		"unclosed literal":             {"SELECT 'x FROM secret", "SELECT"},
		"literal as table":             {"SELECT 1 FROM 'secret'", "SELECT"},
		"quoted name not a word":       {`SELECT 1 FROM "bob@example.com"`, "SELECT"},
		"parameter as table":           {"SELECT 1 FROM $1", "SELECT"},
		"number as table":              {"DELETE FROM 12345", "DELETE"},
		"non-ascii table":              {"SELECT 1 FROM caf\u00e9", "SELECT"},
		"overlong table":               {"SELECT 1 FROM " + longTable, "SELECT"},
		"table past the scan":          {"SELECT " + strings.Repeat("a, ", maxStatementScan) + "b FROM jobs", "SELECT"},
		"unknown first word":           {"secret-value FROM jobs", execName},
		"empty":                        {"", execName},
		"incomplete insert":            {"INSERT", "INSERT"},
		"incomplete update":            {"UPDATE", "UPDATE"},
		"insert with no into":          {"INSERT a b c d INTO jobs", "INSERT"},
		"broken bytes":                 {"\xff\x00'\"$$(", execName},
		"table cut by the scan's end":  {"SELECT 1 FROM " + strings.Repeat(" ", maxStatementScan-len("SELECT 1 FROM ")-2) + "jobs", "SELECT"},
		"table name of maximum length": {"SELECT 1 FROM " + strings.Repeat("a", maxTableName), "SELECT " + strings.Repeat("a", maxTableName)},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := statementSpanName(context.Background(), otelsql.MethodConnExec, test.query)
			if got != test.want {
				t.Fatalf("span name = %q, want %q", got, test.want)
			}

			checkStatementAttributes(t, test.query, got, execName)
		})
	}
}

// checkStatementAttributes requires the attributes to say what the name says.
func checkStatementAttributes(t *testing.T, query, name, fallback string) {
	t.Helper()

	attributes := attribute.NewSet(statementAttributes(context.Background(), otelsql.MethodConnExec, query, nil)...)
	operation, _ := attributes.Value("db.operation.name")
	table, _ := attributes.Value("db.collection.name")

	want := strings.TrimSpace(operation.AsString() + " " + table.AsString())
	if want == "" {
		want = fallback
	}

	if name != want {
		t.Errorf("span name %q and attributes %v disagree", name, attributes.ToSlice())
	}
}

func TestSpansWithoutAStatementKeepTheirName(t *testing.T) {
	t.Parallel()

	for _, method := range []otelsql.Method{
		otelsql.MethodTxCommit, otelsql.MethodTxRollback, otelsql.MethodConnBeginTx, otelsql.MethodConnPing,
	} {
		if got := statementSpanName(context.Background(), method, ""); got != string(method) {
			t.Errorf("span name = %q, want %q", got, method)
		}

		if got := statementAttributes(context.Background(), method, "", nil); got != nil {
			t.Errorf("%s attributes = %v, want none", method, got)
		}
	}
}

func FuzzParseStatement(f *testing.F) {
	for _, seed := range []string{
		"SELECT 1 FROM jobs", "WITH a AS (SELECT $$x$$) UPDATE t SET a = E'\\''", "(((", "/*", "--", "$a", "\"", "INSERT OR", "a.b.",
	} {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, query string) {
		operation, table := parseStatement(query)
		if len(operation)+len(table) > maxTableName+len("DEALLOCATE") || (operation == "" && table != "") {
			t.Fatalf("parseStatement(%q) = %q, %q", query, operation, table)
		}
	})
}

func BenchmarkStatementSpanName(b *testing.B) {
	statements := map[string]string{
		"short": "SELECT id, name FROM jobs WHERE id = $1",
		"wide": "SELECT " + strings.Repeat("jobs.some_column_name, ", 40) +
			"jobs.id FROM jobs JOIN boards ON boards.id = jobs.board_id WHERE jobs.id = $1",
		"cte": "WITH due AS (SELECT id FROM jobs WHERE next_at < $1 ORDER BY next_at LIMIT 10 FOR UPDATE SKIP LOCKED) " +
			"UPDATE jobs SET claimed_at = $2 FROM due WHERE jobs.id = due.id RETURNING jobs.id",
		"scan limit": "SELECT " + strings.Repeat("a, ", maxStatementScan),
	}

	for name, query := range statements {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()

			for b.Loop() {
				statementSpanName(context.Background(), otelsql.MethodConnQuery, query)
			}
		})
	}
}

func BenchmarkStatementAttributes(b *testing.B) {
	b.ReportAllocs()

	for b.Loop() {
		statementAttributes(context.Background(), otelsql.MethodConnQuery, "SELECT id, name FROM jobs WHERE id = $1", nil)
	}
}
