package exec

import (
	"testing"

	"dbcc/internal/dialect/mssql"
	"dbcc/internal/dialect/mysql"
)

func TestLastUse(t *testing.T) {
	my := (&mysql.MySQL{}).Tokenizer()
	ms := (&mssql.MSSQL{}).Tokenizer()
	for _, c := range []struct {
		batch bool
		in    string
		want  string
	}{
		{false, "USE shop", "shop"},
		{false, "use shop;", "shop"},
		{false, "  -- switch\n/* x */ USE crm", "crm"},
		{false, "USE `my db`", "my db"},
		{false, "USE `a``b`", "a`b"},
		{false, "USE crm/*c*/", "crm"},
		{true, "USE [crm]", "crm"},
		{true, "USE [a]]b] ;", "a]b"},
		{true, `USE "x"`, "x"},
		{true, "USE shop;\nSELECT 1\nUSE [crm]\nSELECT 2", "crm"},
		{true, "USE shop SELECT * FROM t", "shop"},
	} {
		tok := my
		if c.batch {
			tok = ms
		}
		if got, ok := LastUse(tok, c.in, c.batch); !ok || got != c.want {
			t.Errorf("%q: %q %v, want %q", c.in, got, ok, c.want)
		}
	}
	for _, c := range []struct {
		batch bool
		in    string
	}{
		{false, "SELECT 1"}, {false, "SELECT 'USE x'"}, {false, "-- USE x\nSELECT 1"},
		{false, "SELECT * FROM t USE INDEX (i)"}, {false, "SELECT * FROM t USE KEY (i)"},
		{false, "USE"}, {false, "SELECT a.use FROM t a"}, {false, "user_id"}, {false, "USER x"},
		{false, "INSERT INTO t VALUES (1, 'because we use it')"},
		{true, "SELECT 1 OPTION (USE HINT('DISABLE_OPTIMIZER_ROWGOAL'))"},
		{true, "SELECT 1 OPTION (USE PLAN N'<xml/>')"},
		{true, "SELECT 'USE x'"}, {true, "-- USE x\nSELECT 1"}, {true, "SELECT user_id FROM t"},
	} {
		tok := my
		if c.batch {
			tok = ms
		}
		if got, ok := LastUse(tok, c.in, c.batch); ok {
			t.Errorf("%q: %q, want no USE", c.in, got)
		}
	}
	if has, _ := UsesUSE("postgres"); has {
		t.Error("PostgreSQL has no USE: SELECT use FROM t must not change the database")
	}
}
