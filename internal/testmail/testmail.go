// Package testmail makes small archives of invented mail for tests.
package testmail

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/deweysasser/notmuchui/stats"
)

// Home is an archive with its own configuration.
type Home struct {
	t       testing.TB
	Program string
	Dir     string
	Config  string
	n       int
}

// Each runs f with every program in NOTMUCHUI_TEST_PROGRAMS (paths separated
// by colons), or else with those of notmuch and notmuchmore that are installed.
func Each(t *testing.T, f func(*testing.T, string)) {
	for _, p := range programs(t) {
		t.Run(filepath.Base(p), func(t *testing.T) { t.Parallel(); f(t, p) })
	}
}

// Program returns the first program that Each would use, for a test that must
// not run in parallel.
func Program(t *testing.T) string { return programs(t)[0] }

func programs(t *testing.T) []string {
	t.Helper()
	programs := filepath.SplitList(os.Getenv("NOTMUCHUI_TEST_PROGRAMS"))
	if len(programs) == 0 {
		for _, name := range []string{"notmuch", "notmuchmore"} {
			if p, err := exec.LookPath(name); err == nil {
				programs = append(programs, p)
			}
		}
	}
	if len(programs) == 0 {
		if os.Getenv("NOTMUCHUI_REQUIRE_PROGRAMS") != "" {
			t.Fatal("neither notmuch nor notmuchmore is installed; name them in NOTMUCHUI_TEST_PROGRAMS")
		}
		t.Skip("neither notmuch nor notmuchmore is installed")
	}
	return programs
}

// Stats sends metrics, with the prefix "t", to StatsD on a local port for the
// rest of the test, which must not run in parallel with others that record
// metrics. The function it returns stops them and gives every line sent.
func Stats(t *testing.T) func() []string {
	t.Helper()
	t.Setenv("NOTMUCHUI_TEST_STATS", "1") // panics if the test is parallel
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	r, err := stats.Start(t.Context(), stats.Config{Prefix: "t", StatsD: conn.LocalAddr().String()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close(context.Background()) })
	return func() []string {
		t.Helper()
		if err := r.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		var lines []string
		buf := make([]byte, 65536)
		for {
			_ = conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
			n, _, err := conn.ReadFrom(buf)
			if err != nil {
				return lines
			}
			lines = append(lines, strings.Split(string(buf[:n]), "\n")...)
		}
	}
}

func New(t testing.TB, program string) *Home {
	h := &Home{t: t, Program: program, Dir: t.TempDir()}
	h.Config = filepath.Join(h.Dir, "config")
	text := fmt.Sprintf("[database]\npath=%s/mail\n[user]\nname=Me\nprimary_email=me@example.org\n[new]\ntags=new;unread\n"+
		"[search]\nexclude_tags=deleted\n[maildir]\nsynchronize_flags=false\n[index]\nheader.Unsubscribe=List-Unsubscribe\n", h.Dir)
	h.must(os.WriteFile(h.Config, []byte(text), 0o600))
	h.must(os.MkdirAll(filepath.Join(h.Dir, "mail"), 0o700))
	return h
}

func (h *Home) must(err error) {
	h.t.Helper()
	if err != nil {
		h.t.Fatal(err)
	}
}

// Add stores a message. Later ones are newer.
func (h *Home) Add(folder, id, from, subject, more string) string {
	h.t.Helper()
	h.n++
	dir := filepath.Join(h.Dir, "mail", folder, "cur")
	h.must(os.MkdirAll(dir, 0o700))
	if !strings.Contains(more, "\n\n") {
		more += "\nbody of " + id + "\n"
	}
	text := fmt.Sprintf("From: %s\nTo: me@example.org\nSubject: %s\nMessage-ID: <%s>\nDate: Thu, 01 Jan 2026 %02d:%02d:%02d +0000\n%s",
		from, subject, id, h.n/3600, h.n/60%60, h.n%60, more)
	file := filepath.Join(dir, fmt.Sprint(h.n))
	h.must(os.WriteFile(file, []byte(text), 0o600))
	return file
}

// Run runs the program and returns its output.
func (h *Home) Run(args ...string) string {
	h.t.Helper()
	cmd := exec.Command(h.Program, args...) // #nosec G204 -- tests run notmuch as named
	cmd.Env = append(os.Environ(), "NOTMUCH_CONFIG="+h.Config)
	out, err := cmd.CombinedOutput()
	if err != nil {
		h.t.Fatalf("%v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// Shop fills the archive with mail that the tests share.
func (h *Home) Shop() *Home {
	for i := range 6 {
		h.Add("one", fmt.Sprintf("shop%d@x", i), `"The Shop" <news@shop.example>`, fmt.Sprintf("Your order %d has shipped", 4470+i),
			"List-Unsubscribe: <https://shop.example/u>\n")
	}
	h.Add("one", "sale@x", `"The Shop" <news@shop.example>`, "Winter sale", "")
	h.Add("two", "bob1@x", "Bob <bob@example.net>", `Order in chaos, "your order" (or) not`, "")
	h.Add("two", "bob2@x", "Bob <bob@example.net>", "Lunch", "")
	h.Add("two", `odd%20"id\@x`, "Eve <eve@example.net>", "<script>alert(1)</script> & more", "")
	h.Run("new", "--quiet")
	return h
}
