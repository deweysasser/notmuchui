package program

import (
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alecthomas/kong"
	"github.com/rs/zerolog"

	"github.com/deweysasser/notmuchui/internal/mail"
	"github.com/deweysasser/notmuchui/internal/testmail"
)

func TestSocketIsPrivate(t *testing.T) {
	dir, err := os.MkdirTemp("", "nmui")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	a := Archive{Socket: filepath.Join(dir, "s")}
	l, err := a.listen()
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if info, err := os.Stat(a.Socket); err != nil || info.Mode().Perm() != 0o600 {
		t.Error(info.Mode(), err)
	}
	if _, err := a.listen(); err == nil {
		t.Error("took a socket that is in use")
	}
}

func TestLocalIsLocal(t *testing.T) {
	l, err := Local{}.listen()
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if !l.Addr().(*net.TCPAddr).IP.IsLoopback() {
		t.Error(l.Addr())
	}
}

func TestWebConfig(t *testing.T) {
	dir := t.TempDir()
	secret := filepath.Join(dir, "secret")
	if err := os.WriteFile(secret, []byte("s\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	head := "public_url: https://x.example/\noidc: {issuer: https://i, client_id: c, client_secret_file: " + secret + "}\n"
	for text, ok := range map[string]bool{
		head + "archives: [{name: a, socket: /s, groups: [g]}, {name: b, socket: /t, subjects: [u]}]": true,
		head + "archives: [{name: a, socket: /s}]":                                                    false,
		head + "archives: [{name: a, socket: /s, groups: [g]}, {name: a, socket: /t, groups: [g]}]":   false,
		head + "archives: [{name: a/b, socket: /s, groups: [g]}]":                                     false,
		head + "archives: [{name: a, groups: [g]}]":                                                   false,
		head + "archives: [{name: a, socket: /s, groups: [g], group: h}]":                             false,
		head + "archives: []": false,
		"public_url: https://x.example\narchives: [{name: a, socket: /s, groups: [g]}]": false,
	} {
		file := filepath.Join(dir, "web.yaml")
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		_, c, err := Web{Config: file}.read()
		if (err == nil) != ok {
			t.Errorf("%s: %v", text, err)
		}
		if ok && (c.OIDC.ClientSecret != "s" || c.OIDC.RedirectURL != "https://x.example/oidc/callback" || !slices.Equal(c.Archives[0].Groups, []string{"g"})) {
			t.Errorf("%+v", c)
		}
	}
}

// The default settings reach the archive.
func TestDefaultProtection(t *testing.T) {
	testmail.Each(t, func(t *testing.T, program string) {
		h := testmail.New(t, program).Shop()
		var o Options
		k, err := kong.New(&o, statsVars, kong.Vars{"version": "test"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := k.Parse([]string{"local", "--program", program, "--notmuch-config", h.Config}); err != nil {
			t.Fatal(err)
		}
		a, err := o.Local.open(t.Context(), filepath.Join(h.Dir, "state"), zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		defer a.Close()
		q := mail.Query{{Text: "*"}}
		p, err := a.Preview(t.Context(), q, mail.Tags{Add: []string{"x"}})
		if err != nil {
			t.Fatal(err)
		}
		for _, tag := range []string{"purge", "purge-since-2020", "new"} {
			_, err := a.Apply(t.Context(), "me", mail.Request{Query: q, Tags: mail.Tags{Add: []string{tag}}, Preview: p})
			if err == nil || mail.AsError(err).Kind != mail.KindInvalid {
				t.Error(tag, err)
			}
		}
		if info, _ := a.Info(t.Context()); !strings.Contains(info.Danger["purge"], "delete") {
			t.Errorf("%+v", info)
		}
	})
}
