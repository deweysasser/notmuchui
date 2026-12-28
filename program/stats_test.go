package program

import (
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/alecthomas/kong"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// statsdServer returns a UDP address and a function that waits for the next packet.
func statsdServer(t *testing.T) (addr string, next func() string) {
	t.Helper()
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return conn.LocalAddr().String(), func() string {
		buf := make([]byte, 65536)
		require.NoError(t, conn.SetReadDeadline(time.Now().Add(2*time.Second)))
		n, _, err := conn.ReadFrom(buf)
		require.NoError(t, err)
		return string(buf[:n])
	}
}

// A notmuch that cannot start is the quickest command to record a metric.
func failingLocal(t *testing.T) []string {
	return []string{"local", "--program", "/nonexistent/notmuch", "--state", t.TempDir()}
}

func TestMain_StatsD(t *testing.T) {
	addr, next := statsdServer(t)
	code, _, _ := runMain(t, append([]string{"--statsd=" + addr}, failingLocal(t)...)...)
	assert.Equal(t, ExitError, code)
	// The prefix defaults to the program name (the test binary's, here); Main
	// flushes before returning.
	assert.Contains(t, next(), filepath.Base(os.Args[0])+".notmuch.runs:1|c|#command:--version,result:failed")
}

func TestMain_StatsEnvironment(t *testing.T) {
	addr, next := statsdServer(t)
	t.Setenv("STATSD_ADDR", addr)
	t.Setenv("STATS_PREFIX", "svc")
	code, _, _ := runMain(t, failingLocal(t)...)
	assert.Equal(t, ExitError, code)
	assert.Contains(t, next(), "svc.notmuch.runs:1|c|#command:--version,result:failed")
}

func TestMain_StatsStartFailure(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = busy.Close() })

	// The command would fail at once, and print nothing, had it run.
	code, stdout, stderr := runMain(t, append([]string{"--prometheus=" + busy.Addr().String(), "--log-format", "json"}, failingLocal(t)...)...)
	assert.Equal(t, ExitError, code)
	assert.Empty(t, stdout, "the command doesn't run")
	assert.Contains(t, stderr, "Starting metrics failed")
	assert.NotContains(t, stderr, "cannot start notmuch", "the command doesn't run")

	code, _, stderr = runMain(t, append([]string{"--otlp-metrics=localhost:4318"}, failingLocal(t)...)...)
	assert.Equal(t, ExitError, code)
	assert.Contains(t, stderr, "not an http(s) URL")
}

// parseStats parses args into Options without running anything.
func parseStats(t *testing.T, args ...string) StatsOptions {
	t.Helper()
	var o Options
	parser, err := kong.New(&o, statsVars, kong.Vars{"version": "test"}, kong.Exit(func(int) { t.Fatal("exit") }))
	require.NoError(t, err)
	_, err = parser.Parse(args)
	require.NoError(t, err)
	return o.StatsOptions
}

func TestStatsSwitches(t *testing.T) {
	isolateLogging(t)
	o := parseStats(t, "--statsd", "--prometheus", "local")
	assert.Equal(t, switchFlag("true"), o.StatsD, "bare switch")
	assert.Equal(t, switchFlag("true"), o.Prometheus, "bare switch")

	o = parseStats(t, "--statsd=metrics", "--prometheus=9100", "local")
	assert.Equal(t, switchFlag("metrics"), o.StatsD)
	assert.Equal(t, switchFlag("9100"), o.Prometheus)

	o = parseStats(t, "local")
	assert.Empty(t, o.StatsD, "off unless switched on")
	assert.Empty(t, o.Prometheus, "off unless switched on")

	t.Setenv("STATSD_ADDR", "true")
	t.Setenv("PROMETHEUS_LISTEN", "false")
	o = parseStats(t, "local")
	assert.Equal(t, switchFlag("true"), o.StatsD)
	assert.Equal(t, switchFlag("false"), o.Prometheus)
}
