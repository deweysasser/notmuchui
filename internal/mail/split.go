package mail

import (
	"regexp"
	"slices"
	"strings"
)

// Split takes a condition as someone typed it apart into those that must all be
// met, and moves a leading "-" or "not" out of the text. Where that could
// change what matches, the text stays whole.
func (t Term) Split() []Term {
	t.Text = strings.TrimSpace(t.Text)
	out := split(t.Text)
	switch {
	case !t.Not && len(out) <= maxTerms/2:
		return out
	case t.Not && len(out) == 1:
		out[0].Not = !out[0].Not
		return out
	}
	return []Term{t}
}

// Split does this with every term, unless they would be too many.
func (q Query) Split() Query {
	var out Query
	for _, t := range q {
		out = append(out, t.Split()...)
	}
	if out = out.Clean(); len(out) > maxTerms {
		return q.Clean()
	}
	return out
}

var (
	fieldName = regexp.MustCompile(`^([\pL\pN_.]+):`)
	joins     = regexp.MustCompile(`^(?i:or|xor|(?:near|adj)(?:/\d+)?)$`)
)

func split(text string) []Term {
	whole := []Term{{Text: text}}
	if !closed(text) {
		return whole
	}
	if bracketed(text) {
		if inner := strings.TrimSpace(text[1 : len(text)-1]); inner != "" {
			return split(inner)
		}
		return whole
	}
	var out []Term
	var fields []string
	operator, not, implicit := "", false, false // operator is the word before
	words := split1(text)
	for i, w := range words {
		lower := strings.ToLower(w)
		switch {
		case joins.MatchString(w):
			return whole
		case lower == "and":
			if operator != "" || i == 0 {
				return whole
			}
			operator = lower
			continue
		case lower == "not":
			if not {
				return whole
			}
			operator, not = lower, true
			continue
		}
		if operator == "" && i > 0 {
			implicit = true
		}
		if operator == "not" && i+1 < len(words) && !slices.Contains([]string{"and", "not"}, strings.ToLower(words[i+1])) {
			return whole // "not a b" is about both
		}
		if rest, minus := strings.CutPrefix(w, "-"); minus {
			if operator != "" {
				return whole
			}
			w, not = rest, true
		}
		if w == "" || strings.ContainsAny(w[:1], "+-") || w == "*" && len(words) > 1 {
			return whole
		}
		if m := fieldName.FindStringSubmatch(w); m != nil && !not {
			fields = append(fields, strings.ToLower(m[1]))
		}
		inner := []Term{{Text: w}}
		if bracketed(w) {
			inner = split(w)
		}
		if not && len(inner) > 1 {
			inner = []Term{{Text: strings.TrimSpace(w[1 : len(w)-1])}}
		}
		if not {
			inner[0].Not = !inner[0].Not
		}
		out = append(out, inner...)
		operator, not = "", false
	}
	if operator != "" || len(out) == 0 {
		return whole
	}
	// Without an operator, notmuch reads tag:a tag:b as "or".
	slices.Sort(fields)
	if implicit && len(slices.Compact(slices.Clone(fields))) < len(fields) {
		return whole
	}
	return out
}

// bracketed says whether one pair of brackets is around all of the text.
func bracketed(text string) bool {
	return len(text) > 1 && text[0] == '(' && text[len(text)-1] == ')' && closed(text[1:len(text)-1])
}

// split1 splits at spaces outside quotes and brackets.
func split1(text string) []string {
	depth, quoted := 0, false
	return strings.FieldsFunc(text, func(r rune) bool {
		switch {
		case r == '"':
			quoted = !quoted
		case quoted:
		case r == '(':
			depth++
		case r == ')':
			depth--
		}
		return !quoted && depth == 0 && (r == ' ' || r == '\t')
	})
}

// closed says whether quotes and brackets in the text are in pairs, so that it
// cannot reach out of brackets around it.
func closed(text string) bool {
	depth, quoted := 0, false
	for _, r := range text {
		switch {
		case r == '"':
			quoted = !quoted
		case quoteMark(r): // may or may not end quotes
			return false
		case r == '(' && !quoted:
			depth++
		case r == ')' && !quoted:
			if depth--; depth < 0 {
				return false
			}
		}
	}
	return depth == 0 && !quoted
}
