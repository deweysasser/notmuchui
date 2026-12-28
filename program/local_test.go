package program

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/deweysasser/notmuchui/internal/testmail"
)

// lockedBuffer is a buffer that the command and the test can share.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// local says where to sign in on Main's stdout, and that it stops on its
// stderr, and ends well when stopped.
func TestLocalRunsAndStops(t *testing.T) {
	h := testmail.New(t, testmail.Program(t)).Shop()
	isolateLogging(t)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	var stdout, stderr lockedBuffer
	done := make(chan int, 1)
	go func() {
		done <- Main(ctx, []string{"local", "--program", h.Program, "--notmuch-config", h.Config,
			"--state", t.TempDir(), "--port", "0"}, &stdout, &stderr)
	}()
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(stdout.String(), "/login?token="); {
		if time.Now().After(deadline) {
			t.Fatalf("no address\nstdout: %s\nstderr: %s", stdout.String(), stderr.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.HasPrefix(stdout.String(), "Open http://127.0.0.1:") {
		t.Error(stdout.String())
	}
	stop()
	select {
	case code := <-done:
		if code != ExitOK {
			t.Errorf("exit %d\n%s", code, stderr.String())
		}
	case <-time.After(20 * time.Second):
		t.Fatal("did not stop")
	}
	for _, want := range []string{"Stopping.", "Stopped."} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("no %q on stderr: %s", want, stderr.String())
		}
	}
}
