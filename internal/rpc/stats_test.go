package rpc

import (
	"context"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"github.com/deweysasser/notmuchui/internal/mail"
	"github.com/deweysasser/notmuchui/internal/testmail"
)

// A change through the helper is counted by the client, by notmuch's runs, and
// as a change. Not in parallel: metrics are global.
func TestMetrics(t *testing.T) {
	h := testmail.New(t, testmail.Program(t)).Shop()
	sent := testmail.Stats(t)
	a := open(t, h)
	defer a.Close()
	dir, err := os.MkdirTemp("", "nmui") // socket paths must be short
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	l, err := net.Listen("unix", dir+"/s")
	if err != nil {
		t.Fatal(err)
	}
	srv := http.Server{Handler: Handler(a, zerolog.Nop())}
	go srv.Serve(l)
	defer srv.Close()
	s := NewClient(dir + "/s")

	c := apply(t, s, terms("from:news@shop.example", `subject:"your order"`), mail.Tags{Add: []string{"receipts"}})
	c = wait(t, s, check(s.Undo(t.Context(), "me", c.ID, false)))
	if _, err := s.Undo(t.Context(), "me", c.ID, false); kind(err) != mail.KindConflict {
		t.Error(err)
	}
	lines := sent()
	for _, want := range []string{
		"t.rpc.calls:1|c|#op:apply,result:ok",
		"t.rpc.calls:1|c|#op:undo,result:conflict",
		"t.notmuch.runs:1|c|#command:tag,result:ok",
		"t.changes:1|c|#kind:change,status:done",
		"t.changes:1|c|#kind:undo,status:undone",
		"t.changes.messages:6|c",
	} {
		if !slices.Contains(lines, want) {
			t.Errorf("no %s in\n%s", want, strings.Join(lines, "\n"))
		}
	}
	for _, prefix := range []string{"t.rpc.duration:", "t.notmuch.duration:"} {
		if !slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, prefix) }) {
			t.Errorf("no %s in\n%s", prefix, strings.Join(lines, "\n"))
		}
	}
	for _, l := range lines {
		if strings.Contains(l, "shop") || strings.Contains(l, "receipts") {
			t.Error("a search or tag in a metric:", l)
		}
	}
}

// Calls that get no answer are counted too, without the helper.
func TestCallMetrics(t *testing.T) {
	sent := testmail.Stats(t)
	s := NewClient(t.TempDir() + "/none")
	if _, err := s.Info(t.Context()); kind(err) != mail.KindInternal {
		t.Error(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.Info(ctx); err == nil {
		t.Error("answered when stopped")
	}
	lines := sent()
	for _, want := range []string{"t.rpc.calls:1|c|#op:info,result:failed", "t.rpc.calls:1|c|#op:info,result:stopped"} {
		if !slices.Contains(lines, want) {
			t.Errorf("no %s in\n%s", want, strings.Join(lines, "\n"))
		}
	}
}
