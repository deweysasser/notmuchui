package program

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMain_Version(t *testing.T) {
	code, stdout, _ := runMain(t, "--version")

	assert.Equal(t, 0, code)
	assert.Equal(t, "unknown\n", stdout)
}

func TestMain_Help(t *testing.T) {
	code, stdout, _ := runMain(t, "--help")

	assert.Equal(t, 0, code)
	assert.Contains(t, stdout, "Usage:")
	assert.Contains(t, stdout, "--log-target")
}

func TestMain_ParseErrors(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"unknown flag", []string{"--bogus"}, "unknown flag --bogus"},
		{"bad enum", []string{"--log-format=xml"}, "--log-format must be one of"},
		{"debug and quiet", []string{"--debug", "--quiet", "local"}, "can't be used together"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, stdout, stderr := runMain(t, tt.args...)

			assert.Equal(t, ExitUsage, code)
			assert.Contains(t, stderr, tt.want)
			assert.Contains(t, stderr, "--help' for usage")
			assert.Empty(t, stdout, "usage errors go only to stderr, and the command must not run")
		})
	}
}

func TestMain_NeedsCommand(t *testing.T) {
	code, stdout, stderr := runMain(t)

	assert.Equal(t, ExitUsage, code)
	assert.Contains(t, stderr, "expected one of")
	assert.Empty(t, stdout)
}

func TestMain_LogsAreJSONOnStderr(t *testing.T) {
	code, stdout, stderr := runMain(t, "--debug", "local", "--program", "/nonexistent/notmuch", "--state", t.TempDir())

	require.Equal(t, ExitError, code)
	assert.Empty(t, stdout, "stdout carries only program output")

	lines := strings.Split(strings.TrimSpace(stderr), "\n")
	require.Len(t, lines, 3) // the archive logs why notmuch did not start, too

	var starting, command, failed map[string]any
	require.NoError(t, json.Unmarshal([]byte(lines[0]), &starting))
	require.NoError(t, json.Unmarshal([]byte(lines[1]), &command))
	require.NoError(t, json.Unmarshal([]byte(lines[2]), &failed))
	assert.Equal(t, "cannot start notmuch", command["message"], "the command logs through the context logger")

	assert.Equal(t, "Starting", starting["message"])
	assert.Equal(t, "unknown", starting["version"])
	assert.Equal(t, "local", starting["command"])
	assert.Equal(t, "debug", starting["level"])
	assert.Equal(t, "DEBUG", starting["severity"])

	assert.Equal(t, "Program failed", failed["message"])
	assert.Contains(t, failed["error"], "/nonexistent/notmuch")
}

func TestMain_EnvironmentConfiguresLogging(t *testing.T) {
	t.Setenv("LOG_LEVEL", "debug")
	t.Setenv("LOG_TARGET", "ecs")

	code, _, stderr := runMain(t, "local", "--program", "/nonexistent/notmuch", "--state", t.TempDir())

	require.Equal(t, ExitError, code)
	assert.Contains(t, stderr, `"@timestamp":`)
	assert.Contains(t, stderr, `"log.level":"debug"`)
}

func TestMain_ConsoleFormat(t *testing.T) {
	code, _, stderr := runMain(t, "--debug", "--log-format=console", "local", "--program", "/nonexistent/notmuch", "--state", t.TempDir())

	require.Equal(t, ExitError, code)
	assert.Contains(t, stderr, "DBG Starting")
	assert.NotContains(t, stderr, "\x1b[", "no color when stderr is not a terminal")
	assert.NotContains(t, stderr, "{")
}
