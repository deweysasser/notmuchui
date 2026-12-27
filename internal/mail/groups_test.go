package mail

import (
	"reflect"
	"strings"
	"testing"
)

func TestGroups(t *testing.T) {
	rule := func(tags string, texts ...string) Rule {
		r := Rule{On: !strings.HasPrefix(tags, "off "), Tags: Tags{Add: strings.Fields(strings.TrimPrefix(tags, "off "))}}
		for _, x := range texts {
			text, not := strings.CutPrefix(x, "!")
			r.Query = append(r.Query, Term{Text: text, Not: not})
		}
		return r
	}
	broken := rule("a", "subject:9")
	broken.Broken = "why"
	for name, c := range map[string]struct {
		rules []Rule
		want  []Group
	}{
		"none":         {nil, nil},
		"one":          {[]Rule{rule("a", "from:x", "to:y")}, nil},
		"one each":     {[]Rule{rule("a", "subject:1"), rule("b", "subject:2"), rule("a", "from:x")}, []Group{{[]int{0, 2}, []int{0, 0}}}},
		"any order":    {[]Rule{rule("a b", "from:x", "subject:1"), rule("b a", "subject:2", "from:x")}, []Group{{[]int{0, 1}, []int{1, 0}}}},
		"two differ":   {[]Rule{rule("a", "from:x", "subject:1"), rule("a", "from:y", "subject:2")}, nil},
		"not and and":  {[]Rule{rule("a", "tag:t", "subject:1"), rule("a", "!tag:t", "subject:2")}, nil},
		"one more":     {[]Rule{rule("a", "from:x"), rule("a", "from:x", "subject:2")}, nil},
		"on and off":   {[]Rule{rule("a", "subject:1"), rule("off a", "subject:2")}, nil},
		"broken":       {[]Rule{rule("a", "subject:1"), broken}, nil},
		"not combined": {[]Rule{rule("a", "subject:1"), rule("a", `subject:"2`), rule("a", "*")}, nil},
		"largest first": {[]Rule{rule("a", "from:x", "subject:1"), rule("a", "from:y", "subject:1"), rule("a", "from:y", "subject:2"), rule("a", "from:y", "subject:3"),
			rule("a", "from:z", "subject:1")}, []Group{{[]int{0, 1, 4}, []int{0, 0, 0}}, {[]int{2, 3}, []int{1, 1}}}},
		"the same twice": {[]Rule{rule("a", "from:x", "subject:1"), rule("a", "from:x", "subject:1")}, []Group{{[]int{0, 1}, []int{0, 0}}}},
	} {
		got := Groups(c.rules)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %v, not %v", name, got, c.want)
		}
		for _, g := range got {
			var q []Query
			for _, i := range g.Rules {
				q = append(q, c.rules[i].Query)
			}
			if _, err := Combine(q); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
	}
}

func TestSame(t *testing.T) {
	rule := func(add []string, q ...Term) Rule { return Rule{Query: q, Tags: Tags{Add: add}} }
	a, b := Term{Text: "from:a"}, Term{Text: "tag:b", Not: true}
	r := rule([]string{"x", "y"}, a, b)
	for _, o := range []Rule{r, rule([]string{"y", "x"}, b, a), rule([]string{"x", "y"}, a, Term{Text: `tag:"b"`, Not: true}, a)} {
		if !r.Same(o) || !o.Same(r) {
			t.Errorf("%v differs", o)
		}
	}
	for _, o := range []Rule{rule([]string{"x"}, a, b), rule([]string{"x", "y"}, a), rule([]string{"x", "y"}, a, Term{Text: "tag:b"}),
		{Query: r.Query, Tags: Tags{Add: r.Tags.Add, Remove: []string{"z"}}}, rule([]string{"x", "y"}, Term{Text: `from:"a"`}, b)} {
		if r.Same(o) || o.Same(r) {
			t.Errorf("%v is the same", o)
		}
	}
}
