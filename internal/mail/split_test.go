package mail

import (
	"slices"
	"strings"
	"testing"
)

func TestSplit(t *testing.T) {
	for _, c := range []struct{ in, want string }{ // ! for not, | between terms
		{"from:a", "from:a"},
		{"-from:a", "!from:a"},
		{"!-from:a", "from:a"},
		{"not tag:x", "!tag:x"},
		{"NOT (a or b)", "!a or b"},
		{"-(a or b)", "!a or b"},
		{"from:a subject:b", "from:a|subject:b"},
		{`from:a and subject:"b and c" -tag:"x y"`, `from:a|subject:"b and c"|!tag:"x y"`},
		{"from:a and not tag:x and tag:y", "from:a|!tag:x|tag:y"},
		{"from:a not tag:x", "from:a|!tag:x"},
		{"a (b or c)", "a|b or c"},
		{"a and (b c)", "a|b|c"},
		{"a and not (b c)", "a|!b c"},
		{"(a b)", "a|b"},
		{"tag:a and tag:b", "tag:a|tag:b"},
		{"tag:a -tag:b -tag:c", "tag:a|!tag:b|!tag:c"},
		{"path:a and path:b", "path:a|path:b"},
		{`date:2w.. from:a`, "date:2w..|from:a"},
		// These stay as they are.
		{"a or b", "a or b"},
		{"a and b or c", "a and b or c"},
		{"(a) or (b)", "(a) or (b)"},
		{"not a b", "not a b"},
		{"a and not b c", "a and not b c"},
		{"path:a path:b", "path:a path:b"},
		{"tag:a from:x tag:b", "tag:a from:x tag:b"},
		{"date:2020 date:2021", "date:2020 date:2021"},
		{"+a b", "+a b"},
		{"a near/3 b", "a near/3 b"},
		{"a and", "a and"}, {"and a", "and a"}, {"-", "-"}, {"--a", "--a"}, {"not not a", "not not a"}, {"a and -b", "a and -b"},
		{`from:"a b`, `from:"a b`}, {"a) (b", "a) (b"}, {"a “b c”", "a “b c”"}, {"*", "*"}, {"* a", "* a"}, {"()", "()"},
		{"!a b", "!a b"},
		{strings.Repeat("a ", 30) + "b", strings.Repeat("a ", 30) + "b"},
	} {
		text, not := strings.CutPrefix(c.in, "!")
		var got []string
		terms := Term{Text: text, Not: not}.Split()
		for _, x := range terms {
			s := x.Text
			if x.Not {
				s = "!" + s
			}
			got = append(got, s)
			if again := x.Split(); !slices.Equal(again, []Term{x}) {
				t.Errorf("%q changes again, to %v", x.Text, again)
			}
		}
		if g := strings.Join(got, "|"); g != c.want {
			t.Errorf("%q: %q, not %q", c.in, g, c.want)
		}
	}
}
