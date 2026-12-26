package mail

import (
	"strings"
	"testing"
)

func TestExpr(t *testing.T) {
	for _, c := range []struct {
		q    Query
		want string
	}{
		{nil, `(and)`},
		{Query{{Text: " * "}}, `(and ())`},
		{Query{{Text: "from:a"}, {Text: `x") or (tag y`, Not: true}}, `(and (infix "from:a") (not (infix "x\") or (tag y")))`},
		{Query{{Text: `a\b`}}, `(and (infix "a\\b"))`},
	} {
		if got, err := c.q.Expr(); err != nil || got != c.want {
			t.Errorf("%v: %s, %v; want %s", c.q, got, err, c.want)
		}
	}
	for _, bad := range []Query{{{Text: ""}}, {{Text: "a\nb"}}, {{Text: "a\x00"}}, {{Text: "\xff"}}, {{Text: strings.Repeat("x", maxTerm+1)}}, make(Query, maxTerms+1)} {
		if e, err := bad.Expr(); err == nil {
			t.Errorf("accepted %.50q", e)
		}
	}
	if _, err := (Query{}).ForChange(); err == nil {
		t.Error("an empty query may not change anything")
	}
}

func TestTags(t *testing.T) {
	good := Tags{Add: []string{"a b", "é", "x/y%"}, Remove: []string{"inbox"}}
	if err := good.Check(); err != nil {
		t.Error(err)
	}
	if got := good.Batch(); got != "+a%20b +%c3%a9 +x/y%25 -inbox" {
		t.Error(got)
	}
	for _, bad := range []Tags{{}, {Add: []string{""}}, {Add: []string{"-a"}}, {Add: []string{"+a"}}, {Add: []string{"/a"}}, {Add: []string{`a"`}}, {Add: []string{`a\`}},
		{Add: []string{"a\n+b"}}, {Add: []string{" a"}}, {Add: []string{"a"}, Remove: []string{"a"}}} {
		if bad.Check() == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}
