package mail

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Term is one condition in notmuch's ordinary query syntax.
type Term struct {
	Text string `json:"text"`
	// Not excludes what the term matches.
	Not bool `json:"not,omitempty"`
}

// Query matches the messages that satisfy every term. No terms match everything.
type Query []Term

const (
	maxTerms = 50
	maxTerm  = 4000
)

// Expr returns the query as an s-expression. Each term stays inside its own
// (infix "…"), so brackets in it cannot change how the terms combine, which
// they could if the texts were joined.
func (q Query) Expr() (string, error) {
	if len(q) > maxTerms {
		return "", Invalid("A search can have at most %d conditions.", maxTerms)
	}
	var b strings.Builder
	b.WriteString("(and")
	for _, t := range q {
		text := strings.TrimSpace(t.Text)
		if text == "" {
			return "", Invalid("A condition is empty.")
		}
		if len(text) > maxTerm {
			return "", Invalid("A condition is too long.")
		}
		if !plain(text) {
			return "", Invalid("A condition contains characters that cannot be searched for.")
		}
		e := "()" // everything; notmuch's infix does not know "*"
		if text != "*" {
			e = "(infix " + quote(text) + ")"
		}
		if t.Not {
			e = "(not " + e + ")"
		}
		b.WriteString(" " + e)
	}
	b.WriteString(")")
	return b.String(), nil
}

// ForChange is Expr for a query that decides what is changed. It must have a
// term, so that a form sent by mistake cannot reach every message.
func (q Query) ForChange() (string, error) {
	if len(q) == 0 {
		return "", Invalid("Type a search first. Use * to mean every message.")
	}
	return q.Expr()
}

// Clean drops empty terms and repeated ones.
func (q Query) Clean() Query {
	out := Query{}
	seen := map[Term]bool{}
	for _, t := range q {
		t.Text = strings.TrimSpace(t.Text)
		if t.Text != "" && !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

// With returns the query with one more term.
func (q Query) With(t Term) Query {
	return append(append(Query{}, q...), t).Clean()
}

// Phrase returns a term such as subject:"your order". Quotes inside the text
// are doubled, which is how the query syntax writes them.
func Phrase(field, text string) string {
	// Even in quotes, a value that starts with / is a regular expression. Words
	// are found without it, but a tag has to be matched exactly.
	if strings.HasPrefix(text, "/") {
		if field == "tag" {
			return `tag:"/^` + strings.ReplaceAll(regexp.QuoteMeta(text), `"`, `""`) + `$/"`
		}
		text = strings.TrimLeft(text, "/")
	}
	return field + `:"` + strings.ReplaceAll(text, `"`, `""`) + `"`
}

// TagExpr matches messages with the tag, IDExpr the message with the ID.
func TagExpr(tag string) string { return "(tag " + quote(tag) + ")" }
func IDExpr(id string) string   { return "(id " + quote(id) + ")" }

func quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

func plain(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}

// CheckID refuses message IDs that could not be written on one line of a batch.
func CheckID(id string) error {
	if id == "" || len(id) > maxTerm || !plain(id) {
		return Invalid("That is not a message ID.")
	}
	return nil
}

// Tags says what to add and remove.
type Tags struct {
	Add    []string `json:"add,omitempty"`
	Remove []string `json:"remove,omitempty"`
}

// Check refuses tags notmuch cannot store or, for " and \, breaks on.
func (t Tags) Check() error {
	if len(t.Add)+len(t.Remove) == 0 {
		return Invalid("Name at least one tag to add or remove.")
	}
	if len(t.Add)+len(t.Remove) > maxTerms {
		return Invalid("That is too many tags at once.")
	}
	seen := map[string]bool{}
	for _, tag := range append(append([]string{}, t.Add...), t.Remove...) {
		switch {
		case tag == "" || len(tag) > 200 || !plain(tag) || tag != strings.TrimSpace(tag):
			return Invalid("%q cannot be used as a tag.", tag)
		case strings.ContainsAny(tag, `"\`):
			return Invalid("The tag %q contains a quote or backslash, which notmuch cannot handle.", tag)
		case strings.ContainsAny(tag[:1], "+-/"):
			return Invalid("The tag %q must not start with +, - or /, which notmuch reads differently.", tag)
		case seen[tag]:
			return Invalid("The tag %q is listed twice.", tag)
		}
		seen[tag] = true
	}
	return nil
}

// Args returns the changes as arguments of `notmuch tag`.
func (t Tags) Args() []string {
	var out []string
	for _, a := range t.Add {
		out = append(out, "+"+a)
	}
	for _, r := range t.Remove {
		out = append(out, "-"+r)
	}
	return out
}

// Batch returns the changes as written in a line for `notmuch tag --batch`.
func (t Tags) Batch() string {
	args := t.Args()
	for i, a := range args {
		args[i] = a[:1] + hex(a[1:])
	}
	return strings.Join(args, " ")
}

func (t Tags) String() string { return strings.Join(t.Args(), " ") }

func hex(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		if c < 0x80 && (unicode.IsLetter(rune(c)) || unicode.IsDigit(rune(c)) || strings.IndexByte("+-_@=.,/", c) >= 0) {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02x", c)
		}
	}
	return b.String()
}
