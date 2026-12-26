package archive

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestReadable(t *testing.T) {
	for _, c := range []struct {
		body, text string
		files      []string
	}{
		{`[{"content-type":"text/plain","content":"hi\n"}]`, "hi", nil},
		{`[{"content-type":"multipart/mixed","content":[{"content-type":"multipart/alternative","content":[{"content-type":"text/plain","content":"plain"},{"content-type":"text/html","content":"<b>x</b>"}]},{"content-type":"application/pdf","filename":"z.pdf","content-length":2}]}]`, "plain", []string{"z.pdf"}},
		{`[{"content-type":"multipart/alternative","content":[{"content-type":"text/plain","content":" "},{"content-type":"text/html","content":"<title>t</title><style>p{}</style><p>a <b>b</b>c&lt;</p><script>x()</script><div>d</div>"}]}]`, "a bc<\n\nd", nil},
		{`[{"content-type":"text/plain","filename":"n.txt","content-disposition":"inline","content":"note"}]`, "note", []string{"n.txt"}},
		{`[{"content-type":"multipart/alternative","content":[{"content-type":"text/html","content":"<p>come</p>"},{"content-type":"text/calendar","content":"BEGIN"}]}]`, "come", nil},
		{`[{"content-type":"message/rfc822","content":[{"headers":{"From":"f","Subject":"s"},"body":[{"content-type":"text/plain","content":"in"}]}]}]`, "Forwarded message\nFrom: f\nSubject: s\n\nin", nil},
	} {
		var parts []part
		if err := json.Unmarshal([]byte(c.body), &parts); err != nil {
			t.Fatal(err)
		}
		if text, files := readable(parts); text != c.text || !slices.Equal(files, c.files) {
			t.Errorf("%q %q, want %q %q", text, files, c.text, c.files)
		}
	}
}
