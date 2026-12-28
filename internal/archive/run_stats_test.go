package archive

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/deweysasser/notmuchui/internal/mail"
	"github.com/deweysasser/notmuchui/internal/testmail"
)

// Each way a run of notmuch ends has its own result. Not in parallel: metrics
// are global.
func TestRunMetrics(t *testing.T) {
	sent := testmail.Stats(t)
	program := filepath.Join(t.TempDir(), "notmuch")
	script := "#!/bin/sh\ncase \"$1\" in\nno) echo nope >&2; exit 1;;\ncrash) kill -9 $$;;\nslow) exec sleep 5;;\nesac\n"
	if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	a := &Archive{cfg: Config{Program: program}, log: zerolog.Nop()}

	if _, err := a.run(t.Context(), nil, false, "ok"); err != nil {
		t.Error(err)
	}
	if _, err := a.run(t.Context(), nil, false, "no"); mail.AsError(err).Kind != mail.KindInvalid {
		t.Error(err)
	}
	if _, err := a.run(t.Context(), nil, false, "crash"); mail.AsError(err).Kind != mail.KindInternal {
		t.Error("a crash is not a refusal:", err)
	}
	short, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := a.run(short, nil, false, "slow"); err == nil {
		t.Error("no timeout")
	}
	stopped, stop := context.WithCancel(t.Context())
	time.AfterFunc(100*time.Millisecond, stop)
	if _, err := a.run(stopped, nil, false, "slow"); err == nil {
		t.Error("not stopped")
	}

	lines := sent()
	for _, want := range []string{
		"t.notmuch.runs:1|c|#command:ok,result:ok",
		"t.notmuch.runs:1|c|#command:no,result:refused",
		"t.notmuch.runs:1|c|#command:crash,result:failed",
		"t.notmuch.runs:1|c|#command:slow,result:timeout",
		"t.notmuch.runs:1|c|#command:slow,result:stopped",
	} {
		if !slices.Contains(lines, want) {
			t.Errorf("no %s in\n%s", want, strings.Join(lines, "\n"))
		}
	}
}
