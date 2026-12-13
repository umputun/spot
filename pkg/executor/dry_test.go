package executor

import (
	"bytes"
	"context"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDry_Run(t *testing.T) {
	ctx := context.Background()
	dry := NewDry(MakeLogs(true, false, nil))

	t.Run("single line", func(t *testing.T) {
		res, err := dry.Run(ctx, "ls -la /srv", nil)
		require.NoError(t, err)
		require.Len(t, res, 1)
		require.Equal(t, "ls -la /srv", res[0])
	})

	t.Run("multi line with blank line", func(t *testing.T) {
		res, err := dry.Run(ctx, "ls -la /srv\n\ndf -h\n", nil)
		require.NoError(t, err)
		require.Equal(t, []string{"ls -la /srv", "", "df -h"}, res)
	})
}

func TestDryUpload(t *testing.T) {
	tempFile, err := os.CreateTemp("", "spot-script")
	require.NoError(t, err)
	defer os.Remove(tempFile.Name())

	content := "line1\nline2\nline3\n"
	_, err = tempFile.WriteString(content)
	require.NoError(t, err)
	tempFile.Close()

	stdout := captureStdOut(t, func() {
		dry := NewDry(MakeLogs(true, false, nil).WithHost("host1.example.com", "host1"))
		err = dry.Upload(context.Background(), tempFile.Name(), "remote/path/spot-script", &UpDownOpts{Mkdir: true})
		require.NoError(t, err)
	})

	t.Log(stdout)

	// check for logs with the "command script" and file content in the output
	assert.Contains(t, stdout, "command script remote/path/spot-script",
		"expected log entry containing 'command script' not found")
	require.Contains(t, stdout, "line1", "expected log entry containing 'line1' not found")
	require.Contains(t, stdout, "line2", "expected log entry containing 'line2' not found")
	require.Contains(t, stdout, "line3", "expected log entry containing 'line3' not found")
}

func TestDryUpload_FileOpenError(t *testing.T) {
	nonExistentFile := "non_existent_file"

	dry := NewDry(MakeLogs(true, false, nil).WithHost("host1.example.com", "host1"))
	err := dry.Upload(context.Background(), nonExistentFile, "remote/path/spot-script", &UpDownOpts{Mkdir: true})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "open non_existent_file", "expected error message containing 'open non_existent_file' not found")
}

func TestDryOperations(t *testing.T) {
	dry := NewDry(MakeLogs(true, false, nil).WithHost("host1.example.com", "host1"))

	testCases := []struct {
		name        string
		operation   func() error
		expectedLog string
	}{
		{
			name: "download",
			operation: func() error {
				return dry.Download(context.Background(), "remote/path", "local/path", &UpDownOpts{Mkdir: true})
			},
			expectedLog: "[DEBUG] download remote/path to local/path, mkdir: true",
		},
		{
			name: "sync",
			operation: func() error {
				_, err := dry.Sync(context.Background(), "local/dir", "remote/dir", &SyncOpts{Delete: true})
				return err
			},
			expectedLog: "[DEBUG] sync local/dir to remote/dir, delete: true",
		},
		{
			name: "delete",
			operation: func() error {
				return dry.Delete(context.Background(), "remote/file", &DeleteOpts{Recursive: true})
			},
			expectedLog: "[DEBUG] delete remote/file, recursive: true",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			buff := bytes.NewBuffer(nil)
			log.SetOutput(buff)
			err := tc.operation()
			require.NoError(t, err)
			stdout := buff.String()
			// check for logs with the expected log entry in the output
			assert.Contains(t, stdout, tc.expectedLog, "expected log entry not found")
		})
	}
}

func TestDryUpload_LineOverScannerLimit(t *testing.T) {
	tempFile, err := os.CreateTemp("", "spot-script")
	require.NoError(t, err)
	defer os.Remove(tempFile.Name())

	line := strings.Repeat("x", 100000)
	_, err = tempFile.WriteString(line + "\n")
	require.NoError(t, err)
	tempFile.Close()

	// not captureStdOut: it writes to an unread os.Pipe and would block past the pipe buffer
	var buf bytes.Buffer
	logs := MakeLogs(true, true, nil).WithHost("host1.example.com", "host1")
	logs.Out = logs.Out.WithWriter(&buf)

	dry := NewDry(logs)
	err = dry.Upload(context.Background(), tempFile.Name(), "remote/path/spot-script", &UpDownOpts{Mkdir: true})
	require.NoError(t, err)
	assert.Contains(t, buf.String(), line)
}

func TestDry_RunLineOverScannerLimit(t *testing.T) {
	defer log.SetOutput(os.Stderr)
	log.SetOutput(io.Discard)

	// MultiWriter returns on the first writer's error, so a colorizedWriter failure used to leave
	// stdoutBuf empty and Run silently returned no lines
	var buf bytes.Buffer
	logs := MakeLogs(true, true, nil)
	logs.Out = logs.Out.WithWriter(&buf)

	cmd := strings.Repeat("x", 100000)
	res, err := NewDry(logs).Run(context.Background(), cmd, nil)
	require.NoError(t, err)
	require.Len(t, res, 1)
	assert.Equal(t, cmd, res[0])
}

func TestDryUpload_MasksMultilineSecret(t *testing.T) {
	script := filepath.Join(t.TempDir(), "spot-script")
	require.NoError(t, os.WriteFile(script, []byte("export PEM=\"line1\nline2\"\n\necho done\n"), 0o600))

	var buf bytes.Buffer
	logs := MakeLogs(true, true, []string{"line1\nline2"}).WithHost("host1.example.com", "host1")
	logs.Out = logs.Out.WithWriter(&buf)
	require.NoError(t, NewDry(logs).Upload(context.Background(), script, "remote/path/spot-script", nil))
	prefix := "[host1 host1.example.com]  > "
	assert.Equal(t, prefix+"export PEM=\"****\"\n"+prefix+"echo done\n", buf.String())
}
