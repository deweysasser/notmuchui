package web

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/deweysasser/notmuchui/internal/mail"
	"github.com/deweysasser/notmuchui/internal/testmail"
)

// Requests are counted by route and status; the address, which holds the
// search, is never part of a metric.
func TestRequestMetrics(t *testing.T) {
	sent := testmail.Stats(t)
	s := newSite(t, noMail{}, noMail{})
	c := s.signedIn("al", "a")
	if status, _ := s.get(c, "/a/a/?q=from:secret@example.org"); status != 200 {
		t.Fatal(status)
	}
	s.get(c, "/nowhere")
	lines := sent()
	for _, want := range []string{
		"t.http.requests:1|c|#route:GET_/a/{archive}/{$},status:200",
		"t.http.requests:1|c|#route:/,status:404", // the catch-all
	} {
		if !slices.Contains(lines, want) {
			t.Errorf("no %s in\n%q", want, lines)
		}
	}
	if !slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, "t.http.duration:") }) {
		t.Errorf("no duration in\n%q", lines)
	}
	for _, l := range lines {
		if strings.Contains(l, "secret") {
			t.Error("a search in a metric:", l)
		}
	}
}

type panicMail struct{ noMail }

func (panicMail) Summary(context.Context) (mail.Summary, error) { panic("broken") }

// A panic is counted, and so is the page it ends with.
func TestPanicMetrics(t *testing.T) {
	sent := testmail.Stats(t)
	s := newSite(t, panicMail{}, noMail{})
	c := s.signedIn("al", "a")
	if status, _ := s.get(c, "/a/a/"); status != 500 {
		t.Error(status)
	}
	lines := sent()
	for _, want := range []string{
		"t.http.panics:1|c|#route:GET_/a/{archive}/{$}",
		"t.http.requests:1|c|#route:GET_/a/{archive}/{$},status:500",
	} {
		if !slices.Contains(lines, want) {
			t.Errorf("no %s in\n%q", want, lines)
		}
	}
}
