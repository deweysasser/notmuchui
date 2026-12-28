package archive

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/deweysasser/notmuchui/internal/mail"
	"github.com/deweysasser/notmuchui/stats"
)

const (
	readTime   = time.Minute
	changeTime = 2 * time.Hour // for one step, which may wait for the index job
	stopTime   = 15 * time.Second
	maxOutput  = 256 << 20
	maxErrText = 2000
)

// run starts notmuch, without a shell, and returns what it prints. partial
// accepts output that came with a failure, as when one of the files is gone.
// It counts and times the runs by notmuch's command, which holds no query.
func (a *Archive) run(ctx context.Context, stdin []byte, partial bool, args ...string) ([]byte, error) {
	start := time.Now()
	out, err := a.notmuch(ctx, stdin, partial, args...)
	result := "ok"
	var known *mail.Error
	switch {
	case err == nil:
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		result = "timeout"
	case ctx.Err() != nil:
		result = "stopped"
	case errors.As(err, &known) && known.Kind == mail.KindInvalid:
		result = "refused"
	default:
		result = "failed"
	}
	stats.Count("notmuch.runs", 1, stats.T("command", args[0]), stats.T("result", result))
	stats.Since("notmuch.duration", start, stats.T("command", args[0]))
	return out, err
}

func (a *Archive) notmuch(ctx context.Context, stdin []byte, partial bool, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, a.cfg.Program, args...) // #nosec G204 -- the program is the operator's; no shell
	cmd.Env = os.Environ()
	if a.cfg.NotmuchConfig != "" {
		cmd.Env = append(cmd.Env, "NOTMUCH_CONFIG="+a.cfg.NotmuchConfig)
	}
	// Ctrl-C in a terminal must not reach it: a change is finished or stopped here.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 5 * time.Second
	cmd.Stdin = bytes.NewReader(stdin)
	var stderr capped
	cmd.Stderr = &stderr
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	start := time.Now()
	if err := cmd.Start(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		a.log.Error().Err(err).Msg("cannot start notmuch")
		return nil, mail.Internal("The notmuch program could not be started.")
	}
	out, readErr := io.ReadAll(io.LimitReader(pipe, maxOutput+1))
	if len(out) > maxOutput || readErr != nil {
		_ = cmd.Process.Kill()
	}
	err = cmd.Wait()
	// The command's name only: arguments and messages hold queries.
	a.log.Debug().Str("command", args[0]).Dur("took", time.Since(start)).Int("exit", cmd.ProcessState.ExitCode()).Msg("notmuch")
	switch {
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case len(out) > maxOutput:
		return nil, mail.Invalid("There are too many results. Narrow the search.")
	case readErr != nil:
		return nil, readErr
	case err != nil && partial && len(out) > 0:
		return out, nil
	case err != nil:
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return nil, err
		}
		if exit.ExitCode() < 0 { // killed by a signal: it crashed, it did not refuse
			a.log.Error().Str("command", args[0]).Str("state", exit.String()).Msg("notmuch was killed")
			return nil, mail.Internal("The notmuch program stopped unexpectedly.")
		}
		text := strings.TrimSpace(stderr.String())
		if text == "" {
			text = err.Error()
		}
		return nil, mail.Invalid("notmuch refused this: %s", strings.ToValidUTF8(text, "?"))
	}
	return out, nil
}

// read is run with the time limit for commands that change nothing.
func (a *Archive) read(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, readTime)
	defer cancel()
	return a.run(ctx, stdin, false, args...)
}

// capped keeps the start of what is written to it.
type capped struct{ bytes.Buffer }

func (c *capped) Write(p []byte) (int, error) {
	if room := maxErrText - c.Len(); room > 0 {
		c.Buffer.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}
