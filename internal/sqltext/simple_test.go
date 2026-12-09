package sqltext

import (
	"reflect"
	"testing"
)

func TestSimpleSelectTable(t *testing.T) {
	my, pg, ms := Tokenizer(NewMySQL()), Tokenizer(NewPostgres()), Tokenizer(NewMSSQL())
	all := []Tokenizer{my, pg, ms}
	type tc struct {
		sql  string
		toks []Tokenizer
		want []string // nil: not simple
	}
	cases := []tc{
		// Positive, all dialects.
		{"select * from foo", all, []string{"foo"}},
		{"SELECT * FROM foo;", all, []string{"foo"}},
		{"select *from foo", all, []string{"foo"}},
		{"select id, name from foo", all, []string{"foo"}},
		{"select f.id, f.name from foo f", all, []string{"foo"}},
		{"select f.id from foo as f where f.id > 3", all, []string{"foo"}},
		{"select foo.* from foo", all, []string{"foo"}},
		{"select s.foo.id from s.foo", all, []string{"s", "foo"}},
		{"select foo.id, *, name from s.foo order by id desc", all, []string{"s", "foo"}},
		{"select * from foo where (a = 1 or b in (select x from y)) and c is not null", all, []string{"foo"}},
		{"select * from foo where a = 'union' order by 1", all, []string{"foo"}},
		{"-- head\nselect /* all */ * from foo", all, []string{"foo"}},
		{"select * from db.s.foo", all, []string{"db", "s", "foo"}},
		{"select top from foo", all, []string{"foo"}}, // a column named top
		// MySQL.
		{"select * from `db`.`foo` limit 10", []Tokenizer{my}, []string{"db", "foo"}},
		{"select `id`, f.`b c` from `foo` `f` limit 5 offset 10", []Tokenizer{my}, []string{"foo"}},
		{"select * from foo # comment", []Tokenizer{my}, []string{"foo"}},
		// PostgreSQL.
		{`select "Id" from "s"."Foo" where "Id" = $1`, []Tokenizer{pg}, []string{"s", "Foo"}},
		{`select * from foo order by id offset 5 rows fetch first 10 rows only`, []Tokenizer{pg, ms}, []string{"foo"}},
		{`select * from foo limit 10`, []Tokenizer{pg}, []string{"foo"}},
		// MSSQL.
		{"SELECT TOP (100) * FROM [dbo].[foo]", []Tokenizer{ms}, []string{"dbo", "foo"}},
		{"SELECT TOP 5 PERCENT id FROM dbo.foo WHERE x = @p", []Tokenizer{ms}, []string{"dbo", "foo"}},
		{`select [id], "name" from [db].[dbo].[foo] f`, []Tokenizer{ms}, []string{"db", "dbo", "foo"}},

		// Negative, all dialects.
		{"", all, nil},
		{"select", all, nil},
		{"select * from", all, nil},
		{"update foo set a = 1", all, nil},
		{"select 1", all, nil},
		{"select 1 from foo", all, nil},
		{"select 'x' from foo", all, nil},
		{"select null from foo", all, nil},
		{"select id as x from foo", all, nil},
		{"select id x from foo", all, nil},
		{"select count(*) from foo", all, nil},
		{"select a + b from foo", all, nil},
		{"select distinct a from foo", all, nil},
		{"select (a) from foo", all, nil},
		{"select (select 1) from foo", all, nil},
		{"select * from foo, bar", all, nil},
		{"select * from foo join bar on foo.id = bar.id", all, nil},
		{"select * from foo f join bar b on f.id = b.id", all, nil},
		{"select * from foo left outer join bar using (id)", all, nil},
		{"select * from foo natural join bar", all, nil},
		{"select * from foo cross join bar", all, nil},
		{"select * from (select * from foo) x", all, nil},
		{"select * from foo group by a", all, nil},
		{"select * from foo where a = 1 group by a having count(*) > 1", all, nil},
		{"select * from foo union select * from bar", all, nil},
		{"select * from foo where a = 1 union all select * from bar", all, nil},
		{"select * from foo where a = 1 intersect select * from bar", all, nil},
		{"select * from foo except select * from bar", all, nil},
		{"with x as (select 1) select * from x", all, nil},
		{"(select * from foo)", all, nil},
		{"select * from foo for update", all, nil},
		{"select * from foo where id = 1 for update", all, nil},
		{"select * into bar from foo", all, nil},
		{"select * from foo where a = 1 into @x", all, nil},
		{"select * from foo; select * from bar", all, nil},
		{"select * from foo f where (a = 1", all, nil},
		{"select * from foo where a = 1)", all, nil},
		{"select b.id from foo f", all, nil},   // qualifier is not the alias
		{"select foo.id from foo f", all, nil}, // must use the alias
		{"select bar.id from foo", all, nil},
		{"select x.foo.id from y.foo", all, nil},
		{"select * from a.b.c.d", all, nil},
		{"select a.b.c.d.e from foo", all, nil},
		{"select row_number() over (order by id) from foo", all, nil},
		{"select * from generate_series(1, 10)", all, nil},
		{"select * from foo window w as (order by id)", all, nil},
		{"select current_timestamp from foo", all, nil},
		// MySQL.
		{`select "id" from foo`, []Tokenizer{my}, nil}, // a string literal
		{"select /*! SQL_NO_CACHE */ * from foo", []Tokenizer{my}, nil},
		{"select * from foo partition (p1)", []Tokenizer{my}, nil},
		{"select * from foo straight_join bar", []Tokenizer{my}, nil},
		{"select * from foo where a = 1 lock in share mode into outfile 'x'", []Tokenizer{my}, nil},
		// PostgreSQL.
		{"select * from only foo", []Tokenizer{pg}, nil},
		{"select * from foo tablesample bernoulli (10)", []Tokenizer{pg}, nil},
		{"select distinct on (a) * from foo", []Tokenizer{pg}, nil},
		{"select * from foo, lateral (select 1) x", []Tokenizer{pg}, nil},
		// MSSQL.
		{"select * from foo with (nolock)", []Tokenizer{ms}, nil},
		{"select * from foo f cross apply bar(f.id) b", []Tokenizer{ms}, nil},
		{"select * from foo where id = 1 for xml auto", []Tokenizer{ms}, nil},
		{"select top (@n) * from foo", []Tokenizer{ms}, nil},
		{"select @x = id from foo", []Tokenizer{ms}, nil},
		{"select * from foo option (recompile)", []Tokenizer{ms}, nil},
		{"select * from db..foo", []Tokenizer{ms}, nil},
	}
	names := map[Tokenizer]string{my: "mysql", pg: "postgres", ms: "mssql"}
	for _, c := range cases {
		for _, tk := range c.toks {
			got, ok := SimpleSelectTable(tk, c.sql)
			if c.want == nil {
				if ok {
					t.Errorf("%s: %q: got %q, want not simple", names[tk], c.sql, got)
				}
				continue
			}
			if !ok || !reflect.DeepEqual(got, c.want) {
				t.Errorf("%s: %q: got %q %v, want %q", names[tk], c.sql, got, ok, c.want)
			}
		}
	}
}
