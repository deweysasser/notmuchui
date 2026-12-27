package mail

import (
	"regexp"
	"slices"
	"strings"
)

// Combine returns a query for what any of the queries matches. Terms that all
// of them have stay as they are; the others become one term, joined by "or".
func Combine(queries []Query) (Query, error) {
	every := Term{Text: "*"}
	rest := make([]Query, len(queries))
	for i, q := range queries {
		rest[i] = slices.DeleteFunc(q.Clean(), func(t Term) bool { return t == every })
	}
	if len(rest) == 0 {
		return nil, Invalid("There is nothing to combine.")
	}
	var common Query
	for _, t := range rest[0] {
		if !slices.ContainsFunc(rest, func(q Query) bool { return !slices.Contains(q, t) }) {
			common = append(common, t)
		}
	}
	var choices []string
	for _, q := range rest {
		q = slices.DeleteFunc(slices.Clone(q), func(t Term) bool { return slices.Contains(common, t) })
		if len(q) == 0 { // it matches whatever the others do
			if len(common) == 0 {
				common = Query{every}
			}
			return common, nil
		}
		some, err := q.choices()
		if err != nil {
			return nil, err
		}
		for _, c := range some {
			if !slices.Contains(choices, c) {
				choices = append(choices, c)
			}
		}
	}
	text := strings.Join(choices, " or ")
	if len(text) > maxTerm {
		return nil, Invalid("Together these conditions are too long for one rule.")
	}
	return append(common, Term{Text: text}), nil
}

// choices writes a query as texts that can be joined by "or".
func (q Query) choices() ([]string, error) {
	var parts []string
	for _, t := range q {
		if t.Text == "*" || !closed(t.Text) {
			return nil, Invalid("The condition %s cannot be combined with others.", t.Text)
		}
		if len(q) == 1 && !t.Not {
			return alternatives(t.Text), nil
		}
		text := group(t.Text)
		if t.Not {
			text = "not " + text
		}
		parts = append(parts, text)
	}
	return []string{brackets(strings.Join(parts, " and "))}, nil
}

// one is a single word or phrase, with or without a field.
var one = regexp.MustCompile(`^(?:[^\s"()+-][^\s"()]*|(?:[\pL\pN_.-]+:)?"(?:[^"]|"")*")$`)

func single(text string) bool { return one.MatchString(text) && !operator.MatchString(text) }

// group keeps a text together among others.
func group(text string) string {
	if single(text) {
		return text
	}
	return brackets(text)
}

func brackets(text string) string {
	if strings.HasSuffix(text, `"`) || strings.HasSuffix(text, ")") {
		return "(" + text + ")"
	}
	return "(" + text + " )" // the bracket could be taken for a part of a /regular expression/
}

// alternatives takes "a or b" apart, as made by Combine, so that combining
// again does not nest. Anything else stays whole.
func alternatives(text string) []string {
	var words []string
	depth, quoted, start := 0, false, 0
	for i, r := range text {
		switch {
		case r == '"':
			quoted = !quoted
		case quoted:
		case r == '(':
			depth++
		case r == ')':
			depth--
		case r == ' ' && depth == 0:
			words = append(words, text[start:i])
			start = i + 1
		}
	}
	words = append(words, text[start:])
	var out []string
	for i, w := range words {
		if i%2 == 1 {
			if w != "or" {
				return []string{group(text)}
			}
			continue
		}
		if !single(w) && !(strings.HasPrefix(w, "(") && strings.HasSuffix(w, ")") && closed(w[1:len(w)-1])) {
			return []string{group(text)}
		}
		out = append(out, w)
	}
	if len(words)%2 == 0 {
		return []string{group(text)}
	}
	return out
}
