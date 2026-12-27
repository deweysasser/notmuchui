package mail

import (
	"slices"
	"strings"
	"testing"
)

func TestCombine(t *testing.T) {
	q := func(texts ...string) (q Query) {
		for _, t := range texts {
			rest, not := strings.CutPrefix(t, "!")
			q = append(q, Term{Text: rest, Not: not})
		}
		return q
	}
	for _, c := range []struct {
		in   []Query
		want Query
	}{
		{[]Query{q(`subject:"a b"`), q("subject:c"), q("subject:c")}, q(`subject:"a b" or subject:c`)},
		{[]Query{q("from:x", "subject:a", "!tag:t"), q("subject:b", "from:x", "!tag:t")}, q("from:x", "!tag:t", "subject:a or subject:b")},
		{[]Query{q("from:x", "subject:a or subject:b"), q("from:x", "subject:c")}, q("from:x", "subject:a or subject:b or subject:c")},
		{[]Query{q("subject:a", "to:me"), q("subject:b", "!to:me")}, q("(subject:a and to:me ) or (subject:b and not to:me )")},
		{[]Query{q("(subject:a and to:me ) or subject:b"), q("subject:c")}, q("(subject:a and to:me ) or subject:b or subject:c")},
		{[]Query{q("!subject:a"), q("subject:b")}, q("(not subject:a ) or subject:b")},
		{[]Query{q("a b"), q("c and d"), q("-e"), q("(f) or"), q("(g) or (h" + ")")}, q("(a b ) or (c and d ) or (-e ) or ((f) or ) or (g) or (h)")},
		{[]Query{q("from:x"), q("from:x", "subject:a")}, q("from:x")}, // the first has the second in it
		{[]Query{q("*"), q("subject:a")}, q("*")},
		{[]Query{q("*", "from:x"), q("from:y")}, q("from:x or from:y")},
		{[]Query{q("subject:/(a|b)/"), q("subject:c")}, q("(subject:/(a|b)/ ) or subject:c")},
	} {
		got, err := Combine(c.in)
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%v: %v, %v; want %v", c.in, got, err, c.want)
		}
	}
	for _, bad := range []string{`a) or (b`, `subject:"a`, `(a`, "subject:“a”", "!*", strings.Repeat("x", maxTerm)} {
		if got, err := Combine([]Query{q(bad), q("subject:b")}); err == nil {
			t.Errorf("%.40s became %.80v", bad, got)
		}
	}
	if _, err := Combine(nil); err == nil {
		t.Error("nothing")
	}
}
