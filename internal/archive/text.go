package archive

import (
	"encoding/json"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

const maxText = 200_000

type part struct {
	Type     string          `json:"content-type"`
	Filename string          `json:"filename"`
	Place    string          `json:"content-disposition"`
	Content  json.RawMessage `json:"content"`
}

// readable returns the text of a message, and the names of its attachments.
func readable(parts []part) (string, []string) {
	var text, files []string
	var walk func([]part, int)
	walk = func(parts []part, depth int) {
		if depth > 50 {
			return
		}
		for _, p := range parts {
			if p.Filename != "" {
				files = append(files, p.Filename)
				if p.Place == "attachment" || p.Type != "text/plain" {
					continue
				}
			}
			var s string
			var sub []part
			switch {
			case p.Type == "multipart/alternative" && json.Unmarshal(p.Content, &sub) == nil:
				walk(plainest(sub), depth+1)
			case strings.HasPrefix(p.Type, "multipart/") && json.Unmarshal(p.Content, &sub) == nil:
				walk(sub, depth+1)
			case p.Type == "message/rfc822":
				var inner []struct {
					Headers map[string]string `json:"headers"`
					Body    []part            `json:"body"`
				}
				if json.Unmarshal(p.Content, &inner) == nil {
					for _, m := range inner {
						text = append(text, "Forwarded message\nFrom: "+m.Headers["From"]+"\nSubject: "+m.Headers["Subject"])
						walk(m.Body, depth+1)
					}
				}
			case json.Unmarshal(p.Content, &s) != nil:
			case p.Type == "text/html":
				text = append(text, htmlText(s))
			default:
				text = append(text, strings.TrimSpace(s))
			}
		}
	}
	walk(parts, 0)
	all := strings.Join(text, "\n\n")
	if len(all) > maxText {
		all = strings.ToValidUTF8(all[:maxText], "") + "\n\n[The rest is not shown.]"
	}
	return all, files
}

// plainest picks one of several forms of the same text.
func plainest(parts []part) []part {
	for _, kind := range []string{"text/plain", "text/html"} {
		for _, p := range parts {
			var s string
			if p.Type == kind && json.Unmarshal(p.Content, &s) == nil && strings.TrimSpace(s) != "" {
				return []part{p}
			}
		}
	}
	if len(parts) > 0 {
		return parts[len(parts)-1:]
	}
	return nil
}

// htmlText returns the words of an HTML document.
func htmlText(s string) string {
	var b strings.Builder
	z := html.NewTokenizer(strings.NewReader(s))
	skip := 0
	for {
		kind := z.Next()
		switch kind {
		case html.ErrorToken:
			var out []string
			for line := range strings.Lines(b.String()) {
				line = strings.Join(strings.Fields(line), " ")
				if line != "" || len(out) > 0 && out[len(out)-1] != "" {
					out = append(out, line)
				}
			}
			return strings.TrimSpace(strings.Join(out, "\n"))
		case html.TextToken:
			if skip == 0 {
				b.WriteString(strings.NewReplacer("\n", " ", "\r", " ").Replace(string(z.Text())))
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			name, _ := z.TagName()
			switch atom.Lookup(name) {
			case atom.Script, atom.Style, atom.Title:
				if kind == html.StartTagToken {
					skip++
				}
			case atom.P, atom.Br, atom.Div, atom.Tr, atom.Li, atom.H1, atom.H2, atom.H3, atom.H4, atom.Table, atom.Hr:
				b.WriteString("\n")
			case atom.Td, atom.Th:
				b.WriteString(" ")
			}
		case html.EndTagToken:
			name, _ := z.TagName()
			switch atom.Lookup(name) {
			case atom.Script, atom.Style, atom.Title:
				skip = max(skip-1, 0)
			case atom.P, atom.Div, atom.Table:
				b.WriteString("\n")
			}
		}
	}
}
