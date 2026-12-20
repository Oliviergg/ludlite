package main

import (
	"reflect"
	"testing"
)

func TestBindNamed(t *testing.T) {
	types := map[string]string{"agence": "text", "annee": "int"}
	vals := map[string]any{"agence": "Lyon", "annee": "2026"}
	cases := []struct{ in, want string }{
		{"select 1 where a = :agence", "select 1 where a = $1::text"},
		{"select :agence, :annee, :agence", "select $1::text, $2::bigint, $1::text"},
		{"select x::text, ':agence', \":agence\" from t", "select x::text, ':agence', \":agence\" from t"},
		{"select 'it''s :agence' -- :agence\n, :annee", "select 'it''s :agence' -- :agence\n, $1::bigint"},
		{"select /* :agence /* nested */ :x */ :annee", "select /* :agence /* nested */ :x */ $1::bigint"},
		{"select $$ :agence $$, $f$ :x $f$, :agence", "select $$ :agence $$, $f$ :x $f$, $1::text"},
		{"select E'\\' :agence', :annee", "select E'\\' :agence', $1::bigint"},
	}
	for _, c := range cases {
		got, _, err := BindNamed(c.in, types, vals)
		if err != nil || got != c.want {
			t.Errorf("BindNamed(%q)\n got  %q (%v)\n want %q", c.in, got, err, c.want)
		}
	}
	_, args, _ := BindNamed("select :agence, :annee", types, vals)
	if !reflect.DeepEqual(args, []any{"Lyon", int64(2026)}) {
		t.Errorf("args = %#v", args)
	}
	if _, _, err := BindNamed("select :inconnu", types, vals); err == nil {
		t.Error("undeclared parameter should fail")
	}
	_, args, _ = BindNamed("select :agence", types, map[string]any{"agence": ""})
	if args[0] != nil {
		t.Errorf("empty value should be NULL, got %#v", args[0])
	}
}

func TestFirstKeyword(t *testing.T) {
	for in, want := range map[string]string{
		"  -- c\n /* x */ (SELECT 1)": "select",
		"with x as (select 1) select": "with",
		"delete from t":               "delete",
	} {
		if got := firstKeyword(in); got != want {
			t.Errorf("firstKeyword(%q) = %q, want %q", in, got, want)
		}
	}
}
