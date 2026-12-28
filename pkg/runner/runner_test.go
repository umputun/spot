package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/umputun/spot/internal/testport"
	"github.com/umputun/spot/pkg/config"
	cmocks "github.com/umputun/spot/pkg/config/mocks"
	"github.com/umputun/spot/pkg/executor"
	"github.com/umputun/spot/pkg/runner/mocks"
	"github.com/umputun/spot/pkg/secrets"
)

func TestProcess_Run(t *testing.T) {
	ctx := context.Background()
	testingHostAndPort, teardown := startTestContainer(t)
	defer teardown()

	logs := executor.MakeLogs(false, false, nil)
	connector, err := executor.NewConnector("testdata/test_ssh_key", time.Second*10, logs)
	require.NoError(t, err)

	t.Run("full playbook", func(t *testing.T) {
		conf, err := config.New("testdata/conf.yml", nil, nil)
		require.NoError(t, err)
		p := Process{
			Concurrency: 1,
			Connector:   connector,
			Playbook:    conf,
			Logs:        logs,
		}
		res, err := p.Run(ctx, "task1", testingHostAndPort)
		require.NoError(t, err)
		assert.Equal(t, 8, res.Commands)
		assert.Equal(t, 1, res.Hosts)
		assert.Equal(t, map[string]string{"bar": "9", "bar2": "10", "baz": "zzzzz", "foo": "6", "foo2": "7"}, res.Vars)
	})

	t.Run("simple playbook", func(t *testing.T) {
		conf, err := config.New("testdata/conf-simple.yml", nil, nil)
		require.NoError(t, err)

		p := Process{
			Concurrency: 1,
			Connector:   connector,
			Playbook:    conf,
			Logs:        logs,
		}
		res, err := p.Run(ctx, "default", testingHostAndPort)
		require.NoError(t, err)
		assert.Equal(t, 7, res.Commands)
		assert.Equal(t, 1, res.Hosts)
	})

	t.Run("simple playbook with only_on skip", func(t *testing.T) {
		conf, err := config.New("testdata/conf-simple.yml", nil, nil)
		require.NoError(t, err)
		conf.Tasks[0].Commands[0].Options.OnlyOn = []string{"not-existing-host"}
		p := Process{
			Concurrency: 1,
			Connector:   connector,
			Playbook:    conf,
			Logs:        logs,
		}
		res, err := p.Run(ctx, "default", testingHostAndPort)
		require.NoError(t, err)
		assert.Equal(t, 6, res.Commands, "should skip one command")
		assert.Equal(t, 1, res.Hosts)
	})

	t.Run("simple playbook with only_on include", func(t *testing.T) {
		conf, err := config.New("testdata/conf-simple.yml", nil, nil)
		require.NoError(t, err)
		conf.Tasks[0].Commands[0].Options.OnlyOn = []string{testingHostAndPort}
		p := Process{
			Concurrency: 1,
			Connector:   connector,
			Playbook:    conf,
			Logs:        logs,
		}
		res, err := p.Run(ctx, "default", testingHostAndPort)
		require.NoError(t, err)
		assert.Equal(t, 7, res.Commands, "should include the only_on command")
		assert.Equal(t, 1, res.Hosts)
	})

	t.Run("with runtime vars", func(t *testing.T) {
		conf, err := config.New("testdata/conf.yml", nil, nil)
		require.NoError(t, err)

		// make target with name "the host" and host/port from testingHostAndPort
		adr, portStr, _ := strings.Cut(testingHostAndPort, ":")
		port, err := strconv.Atoi(portStr)
		require.NoError(t, err)
		tg := conf.Targets["default"]
		tg.Hosts = []config.Destination{{Host: adr, Port: port, Name: "the host"}}
		conf.Targets["default"] = tg

		require.NoError(t, err)
		p := Process{
			Concurrency: 1,
			Connector:   connector,
			Playbook:    conf,
			Logs:        logs,
			Only:        []string{"runtime variables"},
		}
		outWriter := &bytes.Buffer{}
		log.SetOutput(io.MultiWriter(outWriter, os.Stderr))
		res, err := p.Run(ctx, "task1", "default")
		require.NoError(t, err)
		assert.Equal(t, 1, res.Commands)
		assert.Equal(t, 1, res.Hosts)
		assert.Contains(t, outWriter.String(), `name:"the host", cmd:"runtime variables", user:"test", task:"task1"`)
		assert.Contains(t, outWriter.String(), fmt.Sprintf(`host:"%s:`, adr))
	})

	t.Run("copy multiple files", func(t *testing.T) {
		conf, err := config.New("testdata/conf.yml", nil, nil)
		require.NoError(t, err)

		p := Process{
			Concurrency: 1,
			Connector:   connector,
			Playbook:    conf,
			Logs:        logs,
			Only:        []string{"copy multiple files"},
		}

		outWriter := &bytes.Buffer{}
		log.SetOutput(io.MultiWriter(outWriter, os.Stderr))

		res, err := p.Run(ctx, "task1", testingHostAndPort)
		require.NoError(t, err)
		assert.Equal(t, 1, res.Commands)
		assert.Equal(t, 1, res.Hosts)
		assert.Contains(t, outWriter.String(), `upload testdata/conf2.yml to /tmp/conf2.yml`)
		assert.Contains(t, outWriter.String(), `upload testdata/conf-local.yml to /tmp/conf3.yml`)
	})

	t.Run("set variables", func(t *testing.T) {
		conf, err := config.New("testdata/conf.yml", nil, nil)
		require.NoError(t, err)

		p := Process{
			Concurrency: 1,
			Connector:   connector,
			Playbook:    conf,
			Logs:        logs,
			Only:        []string{"copy configuration", "some command", "user variables"},
		}

		outWriter := &bytes.Buffer{}
		log.SetOutput(io.MultiWriter(outWriter, os.Stderr))

		res, err := p.Run(ctx, "task1", testingHostAndPort)
		require.NoError(t, err)
		assert.Equal(t, 3, res.Commands)
		assert.Contains(t, outWriter.String(), `> var foo: 6`)
		assert.Contains(t, outWriter.String(), `> var bar: 9`)
		assert.Contains(t, outWriter.String(), `> var baz: qux`, "was not overwritten")
		assert.Equal(t, map[string]string{"bar": "9", "bar2": "10", "baz": "zzzzz", "foo": "6", "foo2": "7"}, res.Vars)
		assert.Equal(t, map[string]string{"bar2": "10", "foo2": "7"}, res.Registered)
	})

	t.Run("with secrets", func(t *testing.T) {
		sp := secrets.NewMemoryProvider(map[string]string{"FOO": "FOO_SECRET", "BAR": "BAR_SECRET"})
		conf, err := config.New("testdata/conf.yml", nil, sp)
		require.NoError(t, err)

		lgs := executor.MakeLogs(false, false, conf.AllSecretValues())
		conn, err := executor.NewConnector("testdata/test_ssh_key", time.Second*10, lgs)
		require.NoError(t, err)

		p := Process{
			Concurrency: 1,
			Connector:   conn,
			Playbook:    conf,
			Logs:        lgs,
			Only:        []string{"secrets"},
		}
		outWriter := &bytes.Buffer{}
		log.SetOutput(io.MultiWriter(outWriter, os.Stderr))

		res, err := p.Run(ctx, "task1", testingHostAndPort)
		require.NoError(t, err)
		t.Log("out: ", outWriter.String())
		assert.Equal(t, 1, res.Commands)
		assert.Contains(t, outWriter.String(), `FOO=****`)
		assert.Contains(t, outWriter.String(), `BAR=****`)
		assert.Contains(t, outWriter.String(), `secrets: ****,****`)
		assert.NotContains(t, outWriter.String(), "FOO_SECRET")
		assert.NotContains(t, outWriter.String(), "BAR_SECRET")
	})

	t.Run("set variables for copy command", func(t *testing.T) {
		conf, err := config.New("testdata/conf.yml", nil, nil)
		require.NoError(t, err)

		p := Process{
			Concurrency: 1,
			Connector:   connector,
			Playbook:    conf,
			Logs:        logs,
			Only:        []string{"set filename for copy to env", "copy filename from env"},
		}

		outWriter := &bytes.Buffer{}
		log.SetOutput(io.MultiWriter(outWriter, os.Stderr))

		res, err := p.Run(ctx, "task1", testingHostAndPort)
		require.NoError(t, err)
		assert.Equal(t, 2, res.Commands)
		assert.Contains(t, outWriter.String(), ` > setvar filename=testdata/conf.yml`)
		assert.Equal(t, map[string]string{"filename": "testdata/conf.yml"}, res.Vars)
	})

	t.Run("env variables for copy command", func(t *testing.T) {
		conf, err := config.New("testdata/conf.yml", nil, nil)
		require.NoError(t, err)

		cmd := conf.Tasks[0].Commands[19]
		assert.Equal(t, "copy filename from env", cmd.Name)
		cmd.Environment = map[string]string{"filename": "testdata/conf.yml"}
		conf.Tasks[0].Commands[19] = cmd

		p := Process{
			Concurrency: 1,
			Connector:   connector,
			Playbook:    conf,
			Logs:        logs,
			Only:        []string{"copy filename from env"},
		}

		outWriter := &bytes.Buffer{}
		log.SetOutput(io.MultiWriter(outWriter, os.Stderr))

		res, err := p.Run(ctx, "task1", testingHostAndPort)
		require.NoError(t, err)
		assert.Equal(t, 1, res.Commands)
		adr, _, _ := strings.Cut(testingHostAndPort, ":")
		// msg like "uploaded testdata/conf.yml to localhost:/tmp/.spot-1101281563531463808/conf.yml in"
		// adr is localhost or container ip if DOCKER_HOST is set
		assert.Contains(t, outWriter.String(), fmt.Sprintf(`uploaded testdata/conf.yml to %s:/tmp/.spot-`, adr))
		assert.Contains(t, outWriter.String(), `/conf.yml in`)
	})

	t.Run("script with echo, with variables", func(t *testing.T) {
		conf, err := config.New("testdata/conf.yml", nil, nil)
		require.NoError(t, err)

		outWriter := &bytes.Buffer{}
		wr := io.MultiWriter(outWriter, os.Stderr)
		lgs := executor.MakeLogs(false, false, conf.AllSecretValues())
		lgs.Info = lgs.Info.WithWriter(wr)

		conn, err := executor.NewConnector("testdata/test_ssh_key", time.Second*10, lgs)
		require.NoError(t, err)

		p := Process{
			Concurrency: 1,
			Connector:   conn,
			Playbook:    conf,
			Logs:        lgs,
			Only:        []string{"copy configuration", "some command", "echo things"},
		}
		log.SetOutput(io.Discard)
		res, err := p.Run(ctx, "task1", testingHostAndPort)
		require.NoError(t, err)
		assert.Equal(t, 3, res.Commands)
		t.Log("out:\n", outWriter.String())
		assert.Contains(t, outWriter.String(), `completed command "echo things" {echo: vars - 6, 9, zzzzz}`)
	})

	t.Run("script with echo and with variables, verbose", func(t *testing.T) {
		conf, err := config.New("testdata/conf.yml", nil, nil)
		require.NoError(t, err)

		outWriter := &bytes.Buffer{}
		wr := io.MultiWriter(outWriter, os.Stderr)
		lgs := executor.MakeLogs(true, false, conf.AllSecretValues())
		lgs.Info = lgs.Info.WithWriter(wr)

		conn, err := executor.NewConnector("testdata/test_ssh_key", time.Second*10, lgs)
		require.NoError(t, err)

		p := Process{
			Concurrency: 1,
			Connector:   conn,
			Playbook:    conf,
			Logs:        lgs,
			Only:        []string{"copy configuration", "some command", "echo things"},
			Verbose:     true,
		}
		log.SetOutput(io.Discard)
		res, err := p.Run(ctx, "task1", testingHostAndPort)
		require.NoError(t, err)
		assert.Equal(t, 3, res.Commands)
		t.Log("out:\n", outWriter.String())
		assert.Contains(t, outWriter.String(), `completed command "echo things" {echo: vars - 6, 9, zzzzz}`)
	})

	t.Run("echo with variables and sudo, verbose", func(t *testing.T) {
		conf, err := config.New("testdata/conf.yml", nil, nil)
		require.NoError(t, err)

		outWriter := &bytes.Buffer{}
		wr := io.MultiWriter(outWriter, os.Stderr)
		lgs := executor.MakeLogs(true, false, conf.AllSecretValues())
		lgs.Info = lgs.Info.WithWriter(wr)

		conn, err := executor.NewConnector("testdata/test_ssh_key", time.Second*10, lgs)
		require.NoError(t, err)

		p := Process{
			Concurrency: 1,
			Connector:   conn,
			Playbook:    conf,
			Logs:        lgs,
			Only:        []string{"copy configuration", "some command", "echo things sudo"},
			Verbose:     true,
		}
		log.SetOutput(io.Discard)
		res, err := p.Run(ctx, "task1", testingHostAndPort)
		require.NoError(t, err)
		assert.Equal(t, 3, res.Commands)
		t.Log("out:\n", outWriter.String())
		assert.Contains(t, outWriter.String(), `completed command "echo things sudo" {echo: vars - 6, 9, zzzzz`)
		assert.Contains(t, outWriter.String(), `uid=0(root) gid=0(root)`)
	})

	t.Run("delete multiple files", func(t *testing.T) {
		conf, err := config.New("testdata/conf.yml", nil, nil)
		require.NoError(t, err)

		p := Process{
			Concurrency: 1,
			Connector:   connector,
			Playbook:    conf,
			Logs:        logs,
			Only:        []string{"prep multiple files for delete", "delete multiple files"},
		}

		outWriter := &bytes.Buffer{}
		log.SetOutput(io.MultiWriter(outWriter, os.Stderr))

		res, err := p.Run(ctx, "task1", testingHostAndPort)
		require.NoError(t, err)
		assert.Equal(t, 2, res.Commands)
		assert.Equal(t, 1, res.Hosts)
		assert.Contains(t, outWriter.String(), `deleted /tmp/deleteme.1`)
		assert.Contains(t, outWriter.String(), `deleted /tmp/deleteme.2`)
	})

	t.Run("multi-line failed script", func(t *testing.T) {
		conf, err := config.New("testdata/conf.yml", nil, nil)
		require.NoError(t, err)

		p := Process{
			Concurrency: 1,
			Connector:   connector,
			Playbook:    conf,
			Logs:        logs,
		}

		outWriter := &bytes.Buffer{}
		log.SetOutput(io.MultiWriter(outWriter, os.Stderr))

		_, err = p.Run(ctx, "multiline_failed", testingHostAndPort)
		require.ErrorContains(t, err, "failed to run command on remote server: Process exited with status 2")
		assert.Contains(t, outWriter.String(), ` > good command 1`)
		assert.NotContains(t, outWriter.String(), ` > good command 2`)
		assert.NotContains(t, outWriter.String(), ` > good command 3`)
	})

	t.Run("script with task-level user", func(t *testing.T) {
		testingHostAndPort, teardown := startTestContainerWithCustomUser(t, "test2")
		defer teardown()
		conf, err := config.New("testdata/conf.yml", nil, nil)
		require.NoError(t, err)

		p := Process{
			Concurrency: 1,
			Connector:   connector,
			Playbook:    conf,
			Logs:        logs,
		}

		outWriter := &bytes.Buffer{}
		log.SetOutput(io.MultiWriter(outWriter, os.Stderr))

		_, err = p.Run(ctx, "with_task_user", testingHostAndPort)
		require.NoError(t, err)
		assert.Contains(t, outWriter.String(), ` > good command 1`)
		assert.Contains(t, outWriter.String(), `(test2)`)
		assert.Contains(t, outWriter.String(), ` > test2`)
	})

	t.Run("line command operations", func(t *testing.T) {
		conf, err := config.New("testdata/conf-line.yml", nil, nil)
		require.NoError(t, err)

		p := Process{
			Concurrency: 1,
			Connector:   connector,
			Playbook:    conf,
			Logs:        logs,
			Verbose:     true,
		}

		// capture log output to verify test results
		outWriter := &bytes.Buffer{}
		log.SetOutput(io.MultiWriter(outWriter, os.Stderr))

		res, err := p.Run(ctx, "test line operations", testingHostAndPort)
		require.NoError(t, err)
		assert.Equal(t, 21, res.Commands) // all commands in the task including verification steps

		logContent := outWriter.String()

		// verify test ran successfully with all checks passing
		assert.Contains(t, logContent, "✓ Comment lines deleted successfully")
		assert.Contains(t, logContent, "✓ old_config line deleted successfully")
		assert.Contains(t, logContent, "✓ debug setting replaced successfully")
		assert.Contains(t, logContent, "✓ feature setting replaced successfully")
		assert.Contains(t, logContent, "✓ monitoring line appended successfully")
		assert.Contains(t, logContent, "✓ Existing server.port line not duplicated")
		assert.Contains(t, logContent, "✓ Protected file modified successfully with sudo")
		assert.Contains(t, logContent, "✓ Variable substituted correctly")
		assert.Contains(t, logContent, "✓ Anchored match replaced correctly")

		// verify variable substitution
		assert.Contains(t, logContent, "host=localhost") // SPOT_REMOTE_ADDR resolves to localhost in test
		assert.NotContains(t, logContent, "host={SPOT_REMOTE_HOST}")
	})
}

func TestProcess_RunWithSudo(t *testing.T) {
	ctx := context.Background()
	testingHostAndPort, teardown := startTestContainer(t)
	defer teardown()
	logs := executor.MakeLogs(false, false, nil)
	connector, err := executor.NewConnector("testdata/test_ssh_key", time.Second*10, logs)
	require.NoError(t, err)
	conf, err := config.New("testdata/conf.yml", nil, nil)
	require.NoError(t, err)

	t.Run("single line script", func(t *testing.T) {
		p := Process{
			Concurrency: 1,
			Connector:   connector,
			Playbook:    conf,
			Logs:        logs,
			Only:        []string{"root only single line"},
		}

		outWriter := &bytes.Buffer{}
		log.SetOutput(io.MultiWriter(outWriter, os.Stderr))
		res, err := p.Run(ctx, "task1", testingHostAndPort)
		require.NoError(t, err)
		assert.Equal(t, 1, res.Commands)
		assert.Equal(t, 1, res.Hosts)
		assert.Contains(t, outWriter.String(), "passwd")
	})

	t.Run("single line script with var", func(t *testing.T) {
		p := Process{
			Concurrency: 1,
			Connector:   connector,
			Playbook:    conf,
			Logs:        logs,
			Only:        []string{"root only single line with var"},
			SSHShell:    "/bin/sh",
		}

		outWriter := &bytes.Buffer{}
		log.SetOutput(io.MultiWriter(outWriter, os.Stderr))
		res, err := p.Run(ctx, "task1", testingHostAndPort)
		require.NoError(t, err)
		assert.Equal(t, 1, res.Commands)
		assert.Equal(t, 1, res.Hosts)
		assert.Contains(t, outWriter.String(), " > sudo /bin/sh -c 'vvv=123 && echo var=$vvv'")
		assert.Contains(t, outWriter.String(), " > var=123")
	})

	t.Run("multi line script", func(t *testing.T) {
		p := Process{
			Concurrency: 1,
			Connector:   connector,
			Playbook:    conf,
			Logs:        logs,
			Only:        []string{"root only multiline"},
		}

		outWriter := &bytes.Buffer{}
		log.SetOutput(io.MultiWriter(outWriter, os.Stderr))
		res, err := p.Run(ctx, "task1", testingHostAndPort)
		require.NoError(t, err)
		assert.Equal(t, 1, res.Commands)
		assert.Equal(t, 1, res.Hosts)
		assert.Contains(t, outWriter.String(), "passwd")
	})

	t.Run("copy single file with sudo", func(t *testing.T) {
		p := Process{
			Concurrency: 1,
			Connector:   connector,
			Playbook:    conf,
			Logs:        logs,
			Only:        []string{"root only copy single file"},
		}

		outWriter := &bytes.Buffer{}
		log.SetOutput(io.MultiWriter(outWriter, os.Stderr))

		res, err := p.Run(ctx, "task1", testingHostAndPort)
		require.NoError(t, err)
		assert.Equal(t, 1, res.Commands)
		assert.Equal(t, 1, res.Hosts)
		assert.Contains(t, outWriter.String(), "> sudo mv -f '/tmp/.spot-")
		assert.Contains(t, outWriter.String(), "/conf.yml' /srv/conf.yml")

		p.Only = []string{"root only stat /srv/conf.yml"}
		_, err = p.Run(ctx, "task1", testingHostAndPort)
		require.NoError(t, err)
		assert.Contains(t, outWriter.String(), " File: /srv/conf.yml", "file was copied to /srv")
	})

	t.Run("copy glob files with sudo", func(t *testing.T) {
		p := Process{
			Concurrency: 1,
			Connector:   connector,
			Playbook:    conf,
			Logs:        logs,
			Only:        []string{"root only copy multiple files"},
		}

		outWriter := &bytes.Buffer{}
		log.SetOutput(io.MultiWriter(outWriter, os.Stderr))

		res, err := p.Run(ctx, "task1", testingHostAndPort)
		require.NoError(t, err)
		assert.Equal(t, 1, res.Commands)
		assert.Equal(t, 1, res.Hosts)
		assert.Contains(t, outWriter.String(), " > sudo find '/tmp/.spot-", "files were copied to /srv")
		assert.Contains(t, outWriter.String(), `/files' -mindepth 1 -maxdepth 1 -exec sh -c 'mv -f -- "$@" "$0"' /srv '{}' +`,
			"files were copied to /srv")
		assert.Contains(t, outWriter.String(), " > sudo rmdir '/tmp/.spot-", "an unmoved file fails the copy")
		assert.Contains(t, outWriter.String(), "deleted recursively /tmp/.spot-", "tmp dir was removed")

		p.Only = []string{"root only ls /srv"}
		_, err = p.Run(ctx, "task1", testingHostAndPort)
		require.NoError(t, err)
		assert.Contains(t, outWriter.String(), "conf-simple.yml", "file was copied to /srv")

		p.Only = []string{"root only stat /srv/conf.yml"}
		_, err = p.Run(ctx, "task1", testingHostAndPort)
		require.NoError(t, err)
		assert.Contains(t, outWriter.String(), " File: /srv/conf.yml", "file was copied to /srv")
	})

	t.Run("copy single glob match with sudo", func(t *testing.T) {
		p := Process{
			Concurrency: 1,
			Connector:   connector,
			Playbook:    conf,
			Logs:        logs,
			Only:        []string{"root only copy single glob match into dir", "root only copy single glob match as new name"},
		}

		outWriter := &bytes.Buffer{}
		log.SetOutput(io.MultiWriter(outWriter, os.Stderr))

		res, err := p.Run(ctx, "task1", testingHostAndPort)
		require.NoError(t, err)
		assert.Equal(t, 2, res.Commands)

		p.Only = []string{"root only check single glob match copies"}
		_, err = p.Run(ctx, "task1", testingHostAndPort)
		require.NoError(t, err)
		assert.Contains(t, outWriter.String(), "single-glob-copies-ok")
	})
}

func TestProcess_RunDry(t *testing.T) {
	ctx := context.Background()
	testingHostAndPort, teardown := startTestContainer(t)
	defer teardown()

	logs := executor.MakeLogs(false, false, nil)
	connector, err := executor.NewConnector("testdata/test_ssh_key", time.Second*10, logs)
	require.NoError(t, err)
	conf, err := config.New("testdata/conf.yml", nil, nil)
	require.NoError(t, err)

	p := Process{
		Concurrency: 1,
		Connector:   connector,
		Playbook:    conf,
		Logs:        logs,
		Dry:         true,
	}
	res, err := p.Run(ctx, "task1", testingHostAndPort)
	require.NoError(t, err)
	assert.Equal(t, 8, res.Commands)
	assert.Equal(t, 1, res.Hosts)
}

func TestProcess_RunOnlyAndSkip(t *testing.T) {
	ctx := context.Background()
	testingHostAndPort, teardown := startTestContainer(t)
	defer teardown()

	logs := executor.MakeLogs(false, false, nil)
	connector, err := executor.NewConnector("testdata/test_ssh_key", time.Second*10, logs)
	require.NoError(t, err)
	conf, err := config.New("testdata/conf.yml", nil, nil)
	require.NoError(t, err)

	t.Run("only, with auto", func(t *testing.T) {
		p := Process{
			Concurrency: 1,
			Connector:   connector,
			Playbook:    conf,
			Logs:        logs,
			Only:        []string{"show content"},
		}
		res, err := p.Run(ctx, "task1", testingHostAndPort)
		require.NoError(t, err)
		assert.Equal(t, 1, res.Commands)
		assert.Equal(t, 1, res.Hosts)
	})

	t.Run("only, no auto", func(t *testing.T) {
		p := Process{
			Concurrency: 1,
			Connector:   connector,
			Playbook:    conf,
			Logs:        logs,
			Only:        []string{"show content", "no auto cmd"},
		}
		res, err := p.Run(ctx, "task1", testingHostAndPort)
		require.NoError(t, err)
		assert.Equal(t, 2, res.Commands)
		assert.Equal(t, 1, res.Hosts)
	})

	t.Run("skip", func(t *testing.T) {
		p := Process{
			Concurrency: 1,
			Connector:   connector,
			Playbook:    conf,
			Logs:        logs,
			Skip:        []string{"wait", "show content"},
		}
		res, err := p.Run(ctx, "task1", testingHostAndPort)
		require.NoError(t, err)
		assert.Equal(t, 6, res.Commands)
		assert.Equal(t, 1, res.Hosts)
	})
}

func TestProcess_RunVerbose(t *testing.T) {
	ctx := context.Background()
	testingHostAndPort, teardown := startTestContainer(t)
	defer teardown()

	t.Run("verbose task", func(t *testing.T) {
		log.SetOutput(io.Discard)

		logs := executor.MakeLogs(true, false, nil)
		connector, err := executor.NewConnector("testdata/test_ssh_key", time.Second*10, logs)
		require.NoError(t, err)

		conf, err := config.New("testdata/conf.yml", nil, nil)
		require.NoError(t, err)
		p := Process{
			Concurrency: 1,
			Connector:   connector,
			Playbook:    conf,
			Logs:        logs,
			Verbose:     true,
			Skip:        []string{"wait"},
		}
		_, err = p.Run(ctx, "task1", testingHostAndPort)
		require.NoError(t, err)
	})

	t.Run("multi-line script with verbose (1)", func(t *testing.T) {
		log.SetOutput(io.Discard)
		stdout := captureStdOut(t, func() {
			logs := executor.MakeLogs(true, false, nil)
			connector, err := executor.NewConnector("testdata/test_ssh_key", time.Second*10, logs)
			require.NoError(t, err)

			conf, err := config.New("testdata/conf.yml", nil, nil)
			require.NoError(t, err)

			p := Process{
				Concurrency: 1,
				Connector:   connector,
				Playbook:    conf,
				Logs:        logs,
				Only:        []string{"copy configuration", "some command"},
				Verbose:     true,
				Verbose2:    false,
			}

			_, err = p.Run(ctx, "task1", testingHostAndPort)
			require.NoError(t, err)
		})

		t.Log(stdout)
		assert.NotContains(t, stdout, `+ #!/bin/sh`)
		assert.NotContains(t, stdout, `+ du -hcs /srv`)
		assert.Contains(t, stdout, ">       - name: wait\n")
	})

	t.Run("multi-line script with verbose (2)", func(t *testing.T) {
		log.SetOutput(io.Discard)
		stdout := captureStdOut(t, func() {
			logs := executor.MakeLogs(true, false, nil)
			connector, err := executor.NewConnector("testdata/test_ssh_key", time.Second*10, logs)
			require.NoError(t, err)

			conf, err := config.New("testdata/conf.yml", nil, nil)
			require.NoError(t, err)

			p := Process{
				Concurrency: 1,
				Connector:   connector,
				Playbook:    conf,
				Logs:        logs,
				Only:        []string{"copy configuration", "some command"},
				Verbose:     true,
				Verbose2:    true,
			}

			_, err = p.Run(ctx, "task1", testingHostAndPort)
			require.NoError(t, err)
		})

		t.Log(stdout)
		assert.Contains(t, stdout, `+ #!/bin/sh`)
		assert.Contains(t, stdout, `+ du -hcs /srv`)
		assert.Contains(t, stdout, ">       - name: wait\n")
	})
}

func TestProcess_RunLocal(t *testing.T) {
	ctx := context.Background()

	t.Run("multiline secrets in verbose2 output", func(t *testing.T) {
		defer log.SetOutput(log.Writer())
		log.SetOutput(io.Discard)
		t.Setenv("SHELL", "/bin/sh")
		fname := filepath.Join(t.TempDir(), "spot.yml")
		body := "tasks: [{name: t1, commands: [{name: c1, script: \"true\\n\\necho other-value\", options: {local: true, secrets: [PEM]}}, " +
			"{name: c2, script: 'true', options: {local: true, secrets: [OTHER]}}]}]\n"
		require.NoError(t, os.WriteFile(fname, []byte(body), 0o600))
		values := map[string]string{"PEM": "line1$x\nline2\\y\n", "OTHER": "other-value"}
		pbook, err := config.New(fname, nil, &cmocks.SecretsProviderMock{GetFunc: func(key string) (string, error) { return values[key], nil }})
		require.NoError(t, err)

		stdout := captureStdOut(t, func() {
			p := Process{Concurrency: 1, Playbook: pbook, Verbose: true, Verbose2: true,
				Logs: executor.MakeLogs(true, true, pbook.AllSecretValues())}
			_, err := p.Run(ctx, "t1", "localhost")
			require.NoError(t, err)
		})
		assert.NotContains(t, stdout, "line1")
		assert.NotContains(t, stdout, "line2")
		assert.NotContains(t, stdout, "other-value")
		assert.Regexp(t, `\[localhost\] script: \S+/spot-script\d+\n\[localhost\]  \+ `, stdout)
		assert.Contains(t, stdout, `[localhost]  + export PEM="****`)
		assert.Contains(t, stdout, "[localhost]  + true\n[localhost]  + echo ****\n", "blank lines are not shown")
	})

	t.Run("script with percent verbs in verbose2 output", func(t *testing.T) {
		log.SetOutput(io.Discard)
		defer log.SetOutput(os.Stderr)

		stdout := captureStdOut(t, func() {
			logs := executor.MakeLogs(true, false, nil)
			conf, err := config.New("testdata/conf-local-percent.yml", nil, nil)
			require.NoError(t, err)
			p := Process{Concurrency: 1, Playbook: conf, Logs: logs, Verbose: true, Verbose2: true}
			_, err = p.Run(ctx, "default", "localhost")
			require.NoError(t, err)
		})

		t.Log(stdout)
		assert.Contains(t, stdout, `echo "progress 50% done"`)
		assert.Contains(t, stdout, `echo "format %s %d"`)
		assert.NotContains(t, stdout, "%!")
	})

	t.Run("command with local option", func(t *testing.T) {
		var buf bytes.Buffer
		log.SetOutput(&buf)
		defer log.SetOutput(os.Stderr)

		logs := executor.MakeLogs(false, false, nil)
		conf, err := config.New("testdata/conf-local.yml", nil, nil)
		require.NoError(t, err)
		p := Process{
			Concurrency: 1,
			Connector:   nil, // not needed for local execution
			Playbook:    conf,
			Logs:        logs,
			Verbose:     true,
		}
		res, err := p.Run(ctx, "default", "localhost")
		require.NoError(t, err)
		t.Log(buf.String())
		assert.Equal(t, 2, res.Commands)
		assert.Contains(t, buf.String(), "run command \"show content\"")
		assert.Contains(t, buf.String(), "run local command")
	})

	t.Run("process with Local flag forces all local", func(t *testing.T) {
		log.SetOutput(io.Discard)
		defer log.SetOutput(os.Stderr)

		// use simple test config
		conf, err := config.New("testdata/conf-local-test.yml", nil, nil)
		require.NoError(t, err)

		var res ProcResp
		stdout := captureStdOut(t, func() {
			logs := executor.MakeLogs(true, false, nil) // create logs with verbose=true inside capture
			p := Process{
				Concurrency: 1,
				Connector:   nil, // not needed for local execution
				Playbook:    conf,
				Logs:        logs,
				Verbose:     true,
				Local:       true, // force local mode
			}
			// run a simple task
			res, err = p.Run(ctx, "simple_task", "remark42")
		})

		require.NoError(t, err)
		t.Log(stdout)
		assert.Equal(t, 2, res.Commands) // 2 commands run locally once
		assert.Equal(t, 1, res.Hosts)    // only localhost, not the 2 remote hosts
		// should see local execution even for remote commands
		assert.Contains(t, stdout, "[localhost] run command")
		assert.Contains(t, stdout, "[localhost] completed task")
		// should NOT attempt SSH connection
		assert.NotContains(t, stdout, "can't connect")
	})
}

func TestProcess_RunFailed(t *testing.T) {
	ctx := context.Background()
	testingHostAndPort, teardown := startTestContainer(t)
	defer teardown()

	logs := executor.MakeLogs(false, false, nil)
	connector, err := executor.NewConnector("testdata/test_ssh_key", time.Second*10, logs)
	require.NoError(t, err)
	conf, err := config.New("testdata/conf.yml", nil, nil)
	require.NoError(t, err)

	p := Process{
		Concurrency: 1,
		Connector:   connector,
		Playbook:    conf,
		Logs:        logs,
	}
	_, err = p.Run(ctx, "failed_task", testingHostAndPort)
	require.ErrorContains(t, err, `failed command "bad command" on host`)
}

func TestProcess_RunFailed_WithOnError(t *testing.T) {
	ctx := context.Background()
	testingHostAndPort, teardown := startTestContainer(t)
	defer teardown()

	logs := executor.MakeLogs(false, false, nil)
	connector, err := executor.NewConnector("testdata/test_ssh_key", time.Second*10, logs)
	require.NoError(t, err)
	conf, err := config.New("testdata/conf-onerror.yml",
		&config.Overrides{Environment: map[string]string{"var1": "value1", "var2": "value2"}},
		secrets.NewMemoryProvider(map[string]string{"FOO": "FOO_SECRET", "BAR": "BAR_SECRET"}))
	require.NoError(t, err)

	p := Process{
		Concurrency: 1,
		Connector:   connector,
		Playbook:    conf,
		Logs:        logs,
	}

	t.Run("onerror called, single line", func(t *testing.T) {
		var buf bytes.Buffer
		log.SetOutput(&buf)

		_, err = p.Run(ctx, "failed_task_with_onerror_single", testingHostAndPort)
		require.ErrorContains(t, err, `failed command "bad command" on host`)
		t.Log(buf.String())
		require.Contains(t, buf.String(), "> onerror called")
		require.Contains(t, buf.String(), "var: value1", "onerror script has access to env vars")
		require.Contains(t, buf.String(), "secret: BAR_SECRET", "onerror script has access to secrets")
		require.Contains(t, buf.String(), "task: failed_task_with_onerror_single,")
	})

	t.Run("onerror called, multiline", func(t *testing.T) {
		var buf bytes.Buffer
		log.SetOutput(&buf)

		_, err = p.Run(ctx, "failed_task_with_onerror_multiline", testingHostAndPort)
		require.ErrorContains(t, err, `failed command "bad command" on host`)
		t.Log(buf.String())
		require.Contains(t, buf.String(), "> onerror called")
		require.Contains(t, buf.String(), "var: value1", "onerror script has access to env vars")
		require.Contains(t, buf.String(), "secret foo: FOO_SECRET", "onerror script has access to secrets")
		require.Contains(t, buf.String(), "task: failed_task_with_onerror_multiline,")
	})

	t.Run("onerror failed", func(t *testing.T) {
		var buf bytes.Buffer
		log.SetOutput(&buf)

		_, err = p.Run(ctx, "failed_task_with_bad_onerror", testingHostAndPort)
		require.ErrorContains(t, err, `failed command "bad command" on host`)
		t.Log(buf.String())
		require.NotContains(t, buf.String(), "onerror called")
		assert.Contains(t, buf.String(), "[WARN]")
		assert.Contains(t, buf.String(), `can't run on-error command for "failed_task_with_bad_onerror", "exit 1"`)
	})
}

func TestProcess_onErrorKeepsErrorTextOutOfShell(t *testing.T) {
	logs := executor.MakeLogs(false, false, nil)
	tbl := []struct {
		name, onError, errText, expected string
	}{
		{"single quotes, apostrophe in the text", "printf %s 'failed - $SPOT_ERROR' > OUT",
			"can't run script on h1:22", "failed - can t run script on h1:22"},
		{"single quotes, closing payload", "printf %s 'failed - $SPOT_ERROR' > OUT",
			"x'; touch PWN; echo 'y", "failed - x   touch PWN  echo  y"},
		{"double quotes, substitution", `printf %s "failed - {SPOT_ERROR}" > OUT`,
			"x $(touch PWN) `touch PWN` \" y", "failed - x   touch PWN   touch PWN    y"},
		{"no quotes, separator", "echo ${SPOT_ERROR} > OUT", "x;touch PWN", "x touch PWN\n"},
		{"no quotes, newline", "echo ${SPOT_ERROR} > OUT", "x\ntouch PWN", "x touch PWN\n"},
		{"multiline on_error", "true\nprintf %s '${SPOT_ERROR}' > OUT", "a'\ntouch PWN\n'b", "a  touch PWN  b"},
		{"non-ascii text", "printf %s '{SPOT_ERROR}' > OUT", "can't copy /srv/отчёты/résumé.csv", "can t copy /srv/отчёты/résumé.csv"},
		{"variable reference in the text", "printf %s '{SPOT_ERROR}' > OUT", "{FOO} $FOO", " FOO   FOO"},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			out, pwn := filepath.Join(dir, "out"), filepath.Join(dir, "pwn")
			tsk := &config.Task{Name: "task1", OnError: strings.ReplaceAll(tt.onError, "OUT", out)}
			execErr := &execCmdErr{err: errors.New(strings.ReplaceAll(tt.errText, "PWN", pwn)),
				exec: execCmd{tsk: tsk, hostAddr: "h1:22", hostName: "h1",
					cmd: config.Cmd{Environment: map[string]string{"FOO": "foo-value"}}}}

			p := Process{Logs: logs}
			p.onError(context.Background(), execErr)

			assert.NoFileExists(t, pwn)
			res, err := os.ReadFile(out)
			require.NoError(t, err, "on_error has to run")
			assert.Equal(t, strings.ReplaceAll(tt.expected, "PWN", pwn), string(res))
		})
	}
}

func TestProcess_RunEnvReferences(t *testing.T) {
	const capture = "{name: cap, script: \"export CAP='v-{NAME}'\"}, "
	tbl := []struct {
		name, cmds, want string
		err              string
	}{
		{name: "one reference single quotes", cmds: `{script: "echo '$FOO' >> OUT", env: {BAR: yyy, FOO: xxx$BAR}}`, want: "xxxyyy"},
		{name: "chain in the environment", cmds: `{script: "printenv A >> OUT", env: {A: x$B, B: "y${C}", C: "{D}z", D: d}}`, want: "xydz"},
		{name: "chain in a script file", cmds: `{script: "printenv A >> OUT\necho '$A' >> OUT", env: {A: x$B, B: y$C, C: z}}`, want: "xyz\nxyz"},
		{name: "escaped dollar in a nested value", cmds: `{script: "printenv A >> OUT; echo \"$A\" >> OUT", env: {A: "u:$B@h", B: 'p\$x'}}`,
			want: "u:p$x@h\nu:p$x@h"},
		{name: "quoted substitution in a nested value", cmds: `{script: "printenv A >> OUT", env: {A: "x$B", B: '$(echo "a  b")'}}`, want: "xa  b"},
		{name: "two lines in a nested value", cmds: `{script: "printenv A >> OUT", env: {A: "x$B", B: "l1\nl2"}}`, want: "xl1\nl2"},
		{name: "default in a value used by another", cmds: `{script: "printenv DB >> OUT", env: {A: "$DB", DB: "${DB1:-local}", DB1: remote}}`,
			want: "remote"},
		{name: "default from a longer name", cmds: `{script: "printenv DB >> OUT", env: {DB: "${DB1:-local}", DB1: remote}}`, want: "remote"},
		{name: "default in a self used by another", cmds: `{script: "printenv P >> OUT", env: {A: "$P", DB: conf, P: "${DB:-$P}"}}`, want: "conf"},
		{name: "default after a self used by another", cmds: `{script: "printenv P >> OUT", env: {A: "$P", P: "${Z:-$P}", Z: new}}`, want: "base"},
		{name: "chain of defaults in a self", cmds: `{script: "printenv P >> OUT", env: {A: "$P", B: remote, C: "${B:-local}", P: "${C:-$P}"}}`,
			want: "remote"},
		{name: "default from a value that waits", cmds: `{script: "printenv B >> OUT", env: {A: "$P/a", B: "${A:-x}", P: "$P:/opt"}}`,
			want: "base:/opt/a"},
		{name: "default with a longer name than a value that waits", want: "base:x",
			cmds: `{script: "printenv A >> OUT", env: {A: "$P", P: "$P:${APP:-x}"}}`},
		{name: "default in an alias from a value that waits", want: "base",
			cmds: `{script: "printenv B >> OUT", env: {A: "$P", B: $C, C: "${A:-x}", P: "$P"}}`},
		{name: "self with a variable in its name", want: "base:/opt base:/opt base:/opt base:/optt1",
			cmds: `{script: "echo $(printenv A) $Q_{SPOT_TASK} ${Q_{T}} {Q_{T}}$T >> OUT", env: {A: "{Q_{T}}", T: t1, Q_t1: "$Q_t1:/opt"}}`},
		{name: "alias used without a dollar sign", want: "base:/opt/a 3",
			cmds: `{script: "echo $(printenv B) $(printenv N) >> OUT", env: {A: "$P/a", P: "$P:/opt", B: "$(printenv A)", M: "$Q_n", N: "$((M + 1))", Q_n: "$((Q_n + $Q_n))"}}`},
		{name: "word that looks like an alias", want: "base:/opt/A/bin base:/opt/A/bin/b",
			cmds: `{script: "echo $(printenv A) $(printenv B) >> OUT", env: {A: "$P", B: "${A:-x}/b", P: "$P:/opt/A/bin"}}`},
		{name: "default of a self sorted later", want: "base bas",
			cmds: `{script: "echo $(printenv A) $(printenv B) >> OUT", env: {A: "${P:-x}", B: "${P%e}", P: "$P:/opt"}}`},
		{name: "default of a self and a reference to another", want: "base:2",
			cmds: `{script: "printenv A >> OUT", env: {A: "${P:-x}:$Q_n", P: "$P:/opt", Q_n: "$((Q_n + $Q_n))"}}`},
		{name: "default next to a self with a word like the alias", want: "base:base:/A/bin",
			cmds: `{script: "printenv A >> OUT", env: {A: "${P:-x}:$Q_t1", P: "$P:/opt", Q_t1: "$Q_t1:/A/bin"}}`},
		{name: "self inside a default of another", want: "base:/opt",
			cmds: `{script: "printenv A >> OUT", env: {A: "${UNSET_N:-$P}", P: "$P:/opt"}}`},
		{name: "printed value that refers to itself", want: "base",
			cmds: `{script: "printenv A >> OUT", env: {A: "$(printenv P)", P: "$P:/opt"}}`},
		{name: "built-in under its own name", want: "t1 t1-c t1",
			cmds: `{name: c, script: "echo $(printenv SPOT_TASK) $(printenv SPOT_COMMAND) $SPOT_TASK >> OUT", ` +
				`env: {SPOT_TASK: "{SPOT_TASK}", SPOT_COMMAND: "$SPOT_TASK-$SPOT_COMMAND{SPOT_ERROR}"}}`},
		{name: "self in the command name", want: "tool-base:/opt",
			cmds: `{name: "tool-$P", script: "printenv A >> OUT", env: {A: "{SPOT_COMMAND}", P: "$P:/opt"}}`},
		{name: "loop through the command name", err: "refer to each other: A -> B -> A",
			cmds: `{name: "{B}", script: "touch OUT", env: {A: "{SPOT_COMMAND}", B: $A}}`},
		{name: "name with a built-in in it", cmds: `{script: "V_t1=val", register: ["V_{SPOT_TASK}"]}, ` +
			`{script: "echo '$V_{SPOT_TASK} ${V_{SPOT_TASK}} {V_$SPOT_TASK}' >> OUT; printenv E >> OUT", env: {E: "x{V_{SPOT_TASK}}"}}`,
			want: "val val val\nxval"},
		{name: "name with a value in it", cmds: `{script: "echo '$DIR_{T}/x ${DIR_$T} {DIR_{U}}' >> OUT; printenv E >> OUT", ` +
			`env: {T: web, U: $T, DIR_web: /srv, E: "{DIR_{T}}"}}`, want: "/srv/x /srv /srv\n/srv"},
		{name: "name with captured text in it", cmds: `{script: "export T=web"}, {script: "echo '{DIR_{T}}' >> OUT", env: {DIR_web: /srv}}`, want: "/srv"},
		{name: "name with a value in it delete", cmds: `{script: "touch OUT.a OUT.b"}, ` +
			`{delete: {path: "$DIR_{SPOT_TASK}.a"}, env: {DIR_t1: OUT}}, {delete: [{path: "{DIR_{T}}.b"}], env: {T: web, DIR_web: OUT}}, ` +
			`{script: "ls OUT.a OUT.b 2>/dev/null | wc -l | tr -d ' ' >> OUT"}`, want: "0"},
		{name: "loop through a name", cmds: `{script: "touch OUT", env: {A: "{D_{T}}", D_x: x, T: $A}}`, err: "refer to each other: A -> T -> A"},
		{name: "adjacent references", cmds: `{script: "echo '$A$A$B' >> OUT", env: {A: a, B: b}}`, want: "aab"},
		{name: "built-in in a value copy", cmds: `{script: "echo hi > OUT.src"}, {copy: {src: OUT.src, dst: OUT.$A}, env: {A: "{SPOT_TASK}"}}, ` +
			`{script: "cat OUT.t1 >> OUT"}`, want: "hi"},
		{name: "self environment", cmds: `{script: "printenv P >> OUT", env: {P: "$P:/opt"}}`, want: "base:/opt"},
		{name: "self in braces environment", cmds: `{script: "printenv P >> OUT", env: {P: "${P}:{P}"}}`, want: "base:base"},
		{name: "self command", cmds: `{script: "echo \"$P ${P} {P}\" >> OUT", env: {P: "$P:/opt"}}`, want: "base:/opt base:/opt base:/opt"},
		{name: "self single quotes", cmds: `{script: "echo '$P' >> OUT", env: {P: "$P:/opt"}}`, want: "$P"},
		{name: "self script file", cmds: `{script: "printenv P >> OUT\necho $P >> OUT", env: {P: "$P:/opt"}}`, want: "base:/opt\nbase:/opt"},
		{name: "self used by names on both sides", cmds: `{script: "echo $(printenv A) $(printenv Z) >> OUT", ` +
			`env: {A: "$P/a", P: "$P:/opt", Z: "{P}/z"}}`, want: "base:/opt/a base:/opt/z"},
		{name: "self uses another self", cmds: `{script: "printenv P >> OUT", env: {P: "$P:$Q", Q: "$Q:/q"}}`, want: "base:baseq:/q"},
		{name: "self next to another value", want: "base:/opttail base:/opttail base:/opttail",
			cmds: `{script: "echo $(printenv A) $P$S \"$P{S}\" >> OUT", env: {P: "$P:/opt", S: tail, A: "$P$S"}}`},
		{name: "self at the end of a value", want: "base:/opttail base:/opttail",
			cmds: `{script: "echo $(printenv B) ${A}tail >> OUT", env: {P: "$P:/opt", A: "$P", B: "${A}tail"}}`},
		{name: "self next to a value in its own", cmds: `{script: "printenv P >> OUT", env: {P: "$P$S", S: tail}}`, want: "basetail"},
		{name: "self next to a value echo", cmds: `{script: "touch OUT"}, {echo: "$(echo $P >> OUT)", env: {P: "$P$S", S: tail}}`, want: "basetail"},
		{name: "self cond", cmds: `{script: "touch OUT; echo ran >> OUT", cond: "test \"$P\" = base:/opt", env: {P: "$P:/opt"}}`, want: "ran"},
		{name: "self wait", cmds: `{wait: {cmd: "echo $P >> OUT", timeout: 1s, interval: 10ms}, env: {P: "$P:/opt"}}`, want: "base:/opt"},
		{name: "self line", cmds: `{script: "echo a > OUT"}, {line: {file: "OUT$E", match: zz, append: "$P"}, env: {P: "$P:/opt", E: ""}}`,
			want: "a\n$P:/opt"},
		{name: "captured text", cmds: capture + `{script: "echo '$CAP' >> OUT; printenv FOO >> OUT", env: {NAME: n, FOO: "pre-$CAP-{NAME}"}}`,
			want: "v-{NAME}\npre-v-{NAME}-n"},
		{name: "captured text script file", cmds: capture + `{script: "echo $CAP >> OUT\nprintenv FOO >> OUT", env: {NAME: n, FOO: "$CAP"}}`,
			want: "v-{NAME}\nv-{NAME}"},
		{name: "captured text copy", cmds: capture + `{script: "echo hi > OUT.src"}, {copy: {src: OUT.src, dst: OUT.$CAP}, env: {NAME: n}}, ` +
			`{script: "cat 'OUT.v-{NAME}' >> OUT"}`, want: "hi"},
		{name: "captured text list copy", cmds: capture + `{script: "echo hi > OUT.src"}, {copy: [{src: OUT.src, dst: OUT.$CAP}], env: {NAME: n}}, ` +
			`{script: "cat 'OUT.v-{NAME}' >> OUT"}`, want: "hi"},
		{name: "captured json in a substitution", cmds: `{script: "export H='{\"id\":\"a\"}'"}, ` +
			`{script: "printenv F >> OUT", env: {F: "$(printf %s '$G')", G: $H}}`, want: `{"id":"a"}`},
		{name: "captured in single quotes environment", cmds: `{script: "export H='p$X $(id)'"}, {script: "printenv H >> OUT"}, ` +
			`{script: "true", register: [H]}, {script: "printenv H >> OUT"}`, want: "p$X $(id)\np$X $(id)"},
		{name: "captured zero byte", cmds: `{script: "printf 'setvar V=a\\0b\\n'; exit; V=", register: [V]}, ` +
			`{script: "printenv V >> OUT", cond: "true"}`, want: "ab"},
		{name: "captured tab and dollar", cmds: `{script: "export H='a\tb'\nexport D=\"p\\\\\\$x\""}, ` +
			`{script: "printenv F >> OUT; printenv G >> OUT", env: {F: "x$H", G: "u:$D@h"}}`, want: "xa\tb\nu:p$x@h"},
		{name: "captured text list delete", cmds: capture + `{script: "touch OUT.v-n 'OUT.v-{NAME}'"}, {delete: [{path: "OUT.$CAP"}], env: {NAME: n}}, ` +
			`{script: "ls OUT.* | sed 's/.*out.//' >> OUT"}`, want: "v-n"},
		{name: "captured text list sync", cmds: capture + `{script: "mkdir OUT.src; touch OUT.src/f"}, ` +
			`{sync: [{src: OUT.src, dst: "OUT.$CAP"}], env: {NAME: n}}, {script: "ls 'OUT.v-{NAME}' >> OUT"}`, want: "f"},
		{name: "captured dollar in another value", cmds: `{script: "export H='p$X'"}, {script: "printenv F >> OUT; echo \"$F\" >> OUT", ` +
			`env: {F: "pre-$H-$Y", X: BAD, Y: y}}`, want: "pre-p$X-y\npre-p$X-y"},
		{name: "captured dollar line", cmds: `{script: "echo a > OUT"}, {script: "export H='p$X'"}, ` +
			`{line: {file: OUT, match: zz, append: "$F"}, env: {F: "pre-$H-$Y", X: BAD, Y: y}}`, want: "a\npre-p$X-y"},
		{name: "captured text on_exit", cmds: `{script: "true", on_exit: "echo '$CAP' >> OUT", env: {NAME: n}}, {script: "export CAP='v-{NAME}'"}`,
			want: "v-{NAME}"},
		{name: "captured text on_exit without env", cmds: `{script: "true", on_exit: "echo '$CAP' >> OUT"}, {script: "export CAP=x"}`, want: "$CAP"},
		{name: "captured text without env", cmds: capture + `{script: "echo '$CAP' >> OUT"}`, want: "v-{NAME}"},
		{name: "built-in name with template text", cmds: `{name: "c {VER}", script: "echo '$SPOT_COMMAND' >> OUT", env: {VER: v1}}`, want: "c v1"},
		{name: "built-in name that refers to itself", cmds: `{name: "c {VER}", script: "printenv VER >> OUT", env: {VER: "v{SPOT_COMMAND}"}}`, want: "vc "},
		{name: "loop", cmds: `{name: c, script: "touch OUT", env: {A: x$B, B: "y{C}", C: $A}}`, err: "env values refer to each other: A -> B -> C -> A"},
		{name: "loop on_exit runs", cmds: `{name: c, script: "echo script >> OUT", on_exit: "echo exit >> OUT", env: {A: x$B, B: y$A}}`,
			want: "exit", err: "env values refer to each other: A -> B -> A"},
		{name: "loop ignored error", cmds: `{script: "echo one >> OUT", env: {A: x$B, B: y$A}, options: {ignore_errors: true}}, {script: "echo two >> OUT"}`,
			want: "two"},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("SHELL", "/bin/sh")
			t.Setenv("P", "base")
			t.Setenv("Q", "baseq")
			t.Setenv("Q_t1", "base")
			t.Setenv("Q_n", "1")
			dir := t.TempDir()
			out, pbFile := filepath.Join(dir, "out"), filepath.Join(dir, "spot.yml")
			body := "tasks: [{name: t1, commands: [" + strings.ReplaceAll(tt.cmds, "OUT", out) + "]}]\n"
			require.NoError(t, os.WriteFile(pbFile, []byte(body), 0o600))
			pbook, err := config.New(pbFile, nil, nil)
			require.NoError(t, err)
			p := Process{Concurrency: 1, Playbook: pbook, Local: true, Logs: executor.MakeLogs(false, true, nil)}

			_, err = p.Run(t.Context(), "t1", "localhost")
			if tt.err != "" {
				require.ErrorContains(t, err, tt.err)
			} else {
				require.NoError(t, err)
			}
			if tt.want == "" {
				require.NoFileExists(t, out)
				return
			}
			res, err := os.ReadFile(out)
			require.NoError(t, err)
			require.Equal(t, tt.want+"\n", string(res))
		})
	}
}

func TestProcess_RunCapturedTextIsNotExpanded(t *testing.T) {
	tbl := []struct{ name, val string }{
		{name: "substitution", val: "$(echo ran >> OUT)"},
		{name: "backticks", val: "`echo ran >> OUT`"},
		{name: "closing quote", val: `"; echo ran >> OUT; "`},
		{name: "dollars", val: "$2b$10$P"},
		{name: "reference and default", val: "{P} ${P:-x}"},
		{name: "quotes and backslashes", val: `say "hi" \ it's \$P`},
		{name: "tab", val: "a\tb"},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("SHELL", "/bin/sh")
			t.Setenv("P", "base")
			dir := t.TempDir()
			out, src, pbFile := filepath.Join(dir, "out"), filepath.Join(dir, "src"), filepath.Join(dir, "spot.yml")
			val := strings.ReplaceAll(tt.val, "OUT", out)
			require.NoError(t, os.WriteFile(src, []byte(val), 0o600))
			body := `tasks:
  - {name: t1, commands: [{script: "IFS=\nV=$(cat SRC)", register: [V]}, {script: "printenv V >> OUT", cond: "true", on_exit: "printenv V >> OUT"}]}
  - {name: t2, commands: [{wait: {cmd: "printenv V >> OUT", timeout: 1s, interval: 10ms}}, {script: "true\nprintenv V >> OUT"}]}
`
			require.NoError(t, os.WriteFile(pbFile, []byte(strings.NewReplacer("OUT", out, "SRC", src).Replace(body)), 0o600))
			pbook, err := config.New(pbFile, nil, nil)
			require.NoError(t, err)
			p := Process{Concurrency: 1, Playbook: pbook, Local: true, Logs: executor.MakeLogs(false, true, nil)}

			resp, err := p.Run(t.Context(), "t1", "localhost")
			require.NoError(t, err)
			pbook.UpdateRegisteredVars(resp.Registered)
			_, err = p.Run(t.Context(), "t2", "localhost")
			require.NoError(t, err)

			res, err := os.ReadFile(out)
			require.NoError(t, err)
			assert.Equal(t, strings.Repeat(val+"\n", 4), string(res))
		})
	}
}

func TestProcess_RunCapturedNameSetAgain(t *testing.T) {
	const val = "$(echo ran >> OUT)`echo ran >> OUT`$P"
	tbl := []struct{ name, second, wantVar string }{
		{name: "register", second: `"V=new", register: [V]`, wantVar: val},
		{name: "register unchanged", second: `"true", register: [V]`, wantVar: val},
		{name: "register with a variable in the name", second: `"V=new", register: ["{N}"], env: {N: V}`, wantVar: val},
		{name: "export", second: `"export V=new"`, wantVar: val},
		{name: "export in single quotes", second: `"export V='new'"`, wantVar: sqMarker + val},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("SHELL", "/bin/sh")
			t.Setenv("P", "base")
			dir := t.TempDir()
			out, src, pbFile := filepath.Join(dir, "out"), filepath.Join(dir, "src"), filepath.Join(dir, "spot.yml")
			fill := strings.NewReplacer("OUT", out, "SRC", src, "SECOND", tt.second)
			require.NoError(t, os.WriteFile(src, []byte(fill.Replace(val)), 0o600))
			body := `tasks:
  - {name: t1, commands: [{script: "V=$(cat SRC)", register: [V]}, {script: SECOND}, {script: "printenv V >> OUT"}]}
  - {name: t2, commands: [{script: "printenv V >> OUT"}]}
`
			require.NoError(t, os.WriteFile(pbFile, []byte(fill.Replace(body)), 0o600))
			pbook, err := config.New(pbFile, nil, nil)
			require.NoError(t, err)
			p := Process{Concurrency: 1, Playbook: pbook, Local: true, Logs: executor.MakeLogs(false, true, nil)}

			resp, err := p.Run(t.Context(), "t1", "localhost")
			require.NoError(t, err)
			assert.Equal(t, fill.Replace(tt.wantVar), resp.Vars["V"])
			pbook.UpdateRegisteredVars(resp.Registered)
			_, err = p.Run(t.Context(), "t2", "localhost")
			require.NoError(t, err)

			res, err := os.ReadFile(out)
			require.NoError(t, err)
			assert.Equal(t, strings.Repeat(fill.Replace(val)+"\n", 2), string(res))
		})
	}
}

func TestProcess_RunCapturedTextInRegisterName(t *testing.T) {
	tbl := []struct{ name, val, second, want, err string }{
		{name: "plain", val: "x", second: `"D_x=ok", register: ["D_{V}"]`, want: "ok"},
		{name: "dots and dashes", val: "h-1.example", second: `"printf 'setvar D_h-1.example=ok'; exit", register: ["D_{V}"]`, want: "ok"},
		{name: "substitution", val: "$(echo ran >> OUT)", second: `"true", register: ["D_{V}"]`, err: "can't set variable"},
		{name: "separator", val: "x; echo ran >> OUT; #", second: `"true", register: ["D_{V}"]`, err: "can't set variable"},
		{name: "another name", val: "x PATH", second: `"echo 'setvar D_x PATH=/tmp'; exit", register: ["D_{V}"]`, err: "can't set variable"},
		{name: "assignment", val: "x=1", second: `"true", register: ["D_{V}"]`, err: "can't set variable"},
		{name: "empty", val: "", second: `"true", register: ["{V}"]`, err: "can't set variable"},
		{name: "exported name", val: "x PATH", second: `"echo 'setvar D_x PATH=/tmp'; exit\nexport D_{V}=1"`, err: "can't set variable"},
		{name: "name without variables", val: "x", second: `"#!/bin/bash\nD=(ok)", register: ["D[0]"]`, want: "ok"},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("SHELL", "/bin/sh")
			dir := t.TempDir()
			out, src, pbFile := filepath.Join(dir, "out"), filepath.Join(dir, "src"), filepath.Join(dir, "spot.yml")
			fill := strings.NewReplacer("OUT", out, "SRC", src, "SECOND", tt.second)
			require.NoError(t, os.WriteFile(src, []byte(fill.Replace(tt.val)), 0o600))
			body := `tasks: [{name: t1, commands: [{script: "V=$(cat SRC)", register: [V]}, {script: SECOND}]}]`
			require.NoError(t, os.WriteFile(pbFile, []byte(fill.Replace(body)), 0o600))
			pbook, err := config.New(pbFile, nil, nil)
			require.NoError(t, err)
			p := Process{Concurrency: 1, Playbook: pbook, Local: true, Logs: executor.MakeLogs(false, true, nil)}

			resp, err := p.Run(t.Context(), "t1", "localhost")
			assert.NoFileExists(t, out)
			if tt.err != "" {
				require.ErrorContains(t, err, tt.err)
				return
			}
			require.NoError(t, err)
			assert.Contains(t, slices.Collect(maps.Values(resp.Registered)), tt.want)
		})
	}
}

func TestProcess_RunCapturedTextInEnvName(t *testing.T) {
	tbl := []struct{ name, val, second string }{
		{name: "script", val: "$(echo ran >> OUT)", second: `script: "echo ok >> OUT"`},
		{name: "script file", val: "$(echo ran >> OUT)", second: `script: "true\necho ok >> OUT"`},
		{name: "cond", val: "$(echo ran >> OUT)", second: `script: "echo ok >> OUT", cond: "true"`},
		{name: "on_exit", val: "$(echo ran >> OUT)", second: `echo: hi, on_exit: "echo ok >> OUT"`},
		{name: "another name", val: "x PATH", second: `script: "ls / > /dev/null && echo ok >> OUT"`},
		{name: "dots and dashes", val: "h-1.example", second: `script: "true\necho ok >> OUT"`},
		{name: "used in the text", val: "h-1.example", second: `script: "true\necho {D_{V}} >> OUT"`},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("SHELL", "/bin/sh")
			dir := t.TempDir()
			out, src, pbFile := filepath.Join(dir, "out"), filepath.Join(dir, "src"), filepath.Join(dir, "spot.yml")
			fill := strings.NewReplacer("OUT", out, "SRC", src)
			require.NoError(t, os.WriteFile(src, []byte(fill.Replace(tt.val)), 0o600))
			body := `tasks: [{name: t1, commands: [{script: "V=$(cat SRC)", register: [V]}, {` + tt.second + `, env: {"D_{V}": ok}}]}]`
			require.NoError(t, os.WriteFile(pbFile, []byte(fill.Replace(body)), 0o600))
			pbook, err := config.New(pbFile, nil, nil)
			require.NoError(t, err)
			p := Process{Concurrency: 1, Playbook: pbook, Local: true, Logs: executor.MakeLogs(false, true, nil)}

			_, err = p.Run(t.Context(), "t1", "localhost")
			require.NoError(t, err)
			res, err := os.ReadFile(out)
			require.NoError(t, err)
			assert.Equal(t, "ok\n", string(res))
		})
	}
}

func TestProcess_onErrorEnv(t *testing.T) {
	tbl := []struct {
		name, onError, want string
		env                 map[string]string
		captured            map[string]bool
	}{
		{name: "chain", onError: "echo '$A' > OUT", env: map[string]string{"A": "x$B", "B": "y$C", "C": "z"}, want: "xyz"},
		{name: "self", onError: `echo "$P {P}" > OUT`, env: map[string]string{"P": "$P:/opt"}, want: "base:/opt base:/opt"},
		{name: "error text in a value is empty", onError: "echo '[$E] $SPOT_ERROR' > OUT", env: map[string]string{"E": "{SPOT_ERROR}"}, want: "[] boom"},
		{name: "lines from a value", onError: "$HOOK", env: map[string]string{"HOOK": "true\necho '$V' > OUT", "V": "v"}, want: "v"},
		{name: "captured text", onError: "echo '$CAP' > OUT", env: map[string]string{"CAP": "v-{N}", "N": "n"}, captured: map[string]bool{"CAP": true}, want: "v-{N}"},
		{name: "captured text is not run", onError: "printenv CAP >> OUT", env: map[string]string{"CAP": "$(echo ran >> OUT)$P"},
			captured: map[string]bool{"CAP": true}, want: "$(echo ran >> OUT)$P"},
		{name: "loop", onError: "echo ran > OUT", env: map[string]string{"A": "x$B", "B": "y$A"}, want: "ran"},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("SHELL", "/bin/sh")
			t.Setenv("P", "base")
			out := filepath.Join(t.TempDir(), "out")
			env := map[string]string{}
			for k, v := range tt.env {
				env[k] = strings.ReplaceAll(v, "OUT", out)
			}
			tsk := &config.Task{Name: "task1", OnError: strings.ReplaceAll(tt.onError, "OUT", out)}
			p := Process{Logs: executor.MakeLogs(false, true, nil)}
			p.onError(t.Context(), &execCmdErr{err: errors.New("boom"),
				exec: execCmd{tsk: tsk, hostAddr: "h1:22", cmd: config.Cmd{Environment: env, Captured: tt.captured}}})
			res, err := os.ReadFile(out)
			require.NoError(t, err)
			require.Equal(t, strings.ReplaceAll(tt.want, "OUT", out)+"\n", string(res))
		})
	}
}

func TestProcess_RunWithPlaybookTempDir(t *testing.T) {
	ctx := context.Background()
	testingHostAndPort, teardown := startTestContainer(t)
	defer teardown()

	pbFile := filepath.Join(t.TempDir(), "spot.yml")
	require.NoError(t, os.WriteFile(pbFile, []byte(`
user: test
ssh_temp: /tmp/playbook-temp
targets:
  default: {hosts: [{host: "localhost", name: "local"}]}
tasks:
  - name: t1
    commands:
      - name: remote
        script: |
          REMOTE_DIR=$(dirname "$0")
          true
        register: [REMOTE_DIR]
      - name: local
        script: |
          LOCAL_DIR=$(dirname "$0")
          true
        register: [LOCAL_DIR]
        options: {local: true}
`), 0o600))
	conf, err := config.New(pbFile, nil, nil)
	require.NoError(t, err)
	logs := executor.MakeLogs(false, false, nil)
	connector, err := executor.NewConnector("testdata/test_ssh_key", time.Second*10, logs)
	require.NoError(t, err)
	p := Process{Concurrency: 1, Connector: connector, Playbook: conf, Logs: logs}

	res, err := p.Run(ctx, "t1", testingHostAndPort)
	require.NoError(t, err)
	assert.Regexp(t, "^/tmp/playbook-temp/", res.Registered["REMOTE_DIR"])
	assert.NotEmpty(t, res.Registered["LOCAL_DIR"])
	assert.NotContains(t, res.Registered["LOCAL_DIR"], "playbook-temp")
}

func TestProcess_RunSecretsFile(t *testing.T) {
	prep := func(t *testing.T, opts string) (p *Process, provider *cmocks.SecretsProviderMock, out string) {
		t.Helper()
		out = filepath.Join(t.TempDir(), "out")
		fname := filepath.Join(t.TempDir(), "spot.yml")
		body := fmt.Sprintf("tasks: [{name: t1, on_error: 'echo failed > %s', commands: [{name: c1, "+
			"secrets_file: {dst: /srv/app/.env, vars: [{name: A, key: k1}]}%s}]}]\n", out, opts)
		require.NoError(t, os.WriteFile(fname, []byte(body), 0o600))
		provider = &cmocks.SecretsProviderMock{GetFunc: func(string) (string, error) { return "val", nil }}
		pbook, err := config.New(fname, nil, provider)
		require.NoError(t, err)
		return &Process{Concurrency: 1, Playbook: pbook, Logs: executor.MakeLogs(false, false, nil)}, provider, out
	}

	t.Run("local mode refused, on_error called", func(t *testing.T) {
		p, provider, out := prep(t, "")
		p.Local = true
		_, err := p.Run(context.Background(), "t1", "localhost")
		require.ErrorContains(t, err, "can't install secrets file /srv/app/.env, it needs a remote host")
		assert.Empty(t, provider.GetCalls())
		assert.FileExists(t, out)
	})

	t.Run("dry local run", func(t *testing.T) {
		p, provider, out := prep(t, ", cond: 'true'")
		p.Local, p.Dry = true, true
		res, err := p.Run(context.Background(), "t1", "localhost")
		require.NoError(t, err)
		assert.Equal(t, 1, res.Commands)
		assert.Empty(t, provider.GetCalls())
		assert.NoFileExists(t, out)
	})
}

func TestProcess_tempDir(t *testing.T) {
	tbl := []struct {
		name            string
		flag            string
		cmdDir          string
		local, allLocal bool
		expected        string
	}{
		{name: "nothing set"},
		{name: "playbook, remote command", cmdDir: "/var/spot", expected: "/var/spot"},
		{name: "playbook, local command", cmdDir: "/var/spot", local: true},
		{name: "playbook, local mode", cmdDir: "/var/spot", allLocal: true},
		{name: "flag over playbook", flag: "/flag", cmdDir: "/var/spot", expected: "/flag"},
		{name: "flag, local command", flag: "/flag", cmdDir: "/var/spot", local: true, expected: "/flag"},
		{name: "flag, local mode", flag: "/flag", cmdDir: "/var/spot", allLocal: true, expected: "/flag"},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			p := Process{SSHTempDir: tt.flag, Local: tt.allLocal}
			cmd := config.Cmd{SSHTempDir: tt.cmdDir, Options: config.CmdOptions{Local: tt.local}}
			assert.Equal(t, tt.expected, p.tempDir(cmd))
		})
	}
}

func TestProcess_RunLocalTempDir(t *testing.T) {
	const next = `, {script: "echo next >> OUT"}`
	tbl := []struct{ name, cmds, want string }{
		{name: "script", cmds: `{script: "echo one >> OUT\necho two >> OUT"}`, want: "one\ntwo"},
		{name: "false cond", cmds: `{script: "echo ran >> OUT", cond: "echo checked >> OUT\nfalse"}` + next, want: "checked\nnext"},
		{name: "true inverted cond", cmds: `{script: "echo ran >> OUT", cond: "! echo checked >> OUT\ntrue"}` + next, want: "checked\nnext"},
		{name: "wait", cmds: `{wait: {cmd: "echo checked >> OUT\ntrue", timeout: 300ms, interval: 10ms}}` + next, want: "checked\nnext"},
		{name: "on_exit", cmds: `{script: "true", on_exit: "echo one >> OUT\necho two >> OUT"}`, want: "one\ntwo"},
	}
	// the name of a subtest is a part of t.TempDir, so it has no shell characters
	dirs := []struct{ name, dir string }{
		{name: "plain", dir: "BASE/tmp"},
		{name: "space", dir: "BASE/Deploy Staging"},
		{name: "apostrophe", dir: "BASE/it's"},
		{name: "backslash", dir: `BASE/back\slash`},
		{name: "relative like an assignment", dir: "a=b"},
	}
	// Local.Run takes off the outer quotes only if the command starts with the shell that runs it, here $SHELL.
	// without options.local the command starts with /bin/sh, with it always with $SHELL
	for _, shell := range []string{"/bin/sh", "bash", "zsh", "fish"} {
		for _, local := range []bool{false, true} {
			for _, dir := range dirs {
				for _, tt := range tbl {
					t.Run(fmt.Sprintf("%s/options.local %v/%s/%s", shell, local, dir.name, tt.name), func(t *testing.T) {
						path, err := exec.LookPath(shell)
						if err != nil {
							t.Skipf("%s is not installed", shell)
						}
						t.Setenv("SHELL", path)
						base := t.TempDir()
						t.Chdir(base)
						out, pbFile, tmp := filepath.Join(base, "out"), filepath.Join(base, "spot.yml"), strings.ReplaceAll(dir.dir, "BASE", base)
						body := fmt.Sprintf("tasks: [{name: t1, options: {local: %v}, commands: [%s]}]\n", local, strings.ReplaceAll(tt.cmds, "OUT", out))
						require.NoError(t, os.WriteFile(pbFile, []byte(body), 0o600))
						pbook, err := config.New(pbFile, nil, nil)
						require.NoError(t, err)
						p := Process{Concurrency: 1, Playbook: pbook, Local: true, SSHShell: "/bin/sh", SSHTempDir: tmp,
							Logs: executor.MakeLogs(false, true, nil)}

						_, err = p.Run(t.Context(), "t1", "localhost")
						require.NoError(t, err)
						res, err := os.ReadFile(out)
						require.NoError(t, err, "nothing ran")
						require.Equal(t, tt.want+"\n", string(res))
						left, err := os.ReadDir(tmp)
						require.NoError(t, err)
						require.Empty(t, left, "the script is removed")
					})
				}
			}
		}
	}
}

func TestProcess_RunFailedErrIgnored(t *testing.T) {
	ctx := context.Background()
	testingHostAndPort, teardown := startTestContainer(t)
	defer teardown()

	logs := executor.MakeLogs(false, false, nil)
	connector, err := executor.NewConnector("testdata/test_ssh_key", time.Second*10, logs)
	require.NoError(t, err)
	conf, err := config.New("testdata/conf.yml", nil, nil)
	require.NoError(t, err)
	require.Equal(t, "failed_task", conf.Tasks[1].Name)
	conf.Tasks[1].Commands[1].Options.IgnoreErrors = true
	p := Process{
		Concurrency: 1,
		Connector:   connector,
		Playbook:    conf,
		Logs:        logs,
	}
	_, err = p.Run(ctx, "failed_task", testingHostAndPort)
	require.NoError(t, err, "error ignored")
}

func TestProcess_RunWithOnExit(t *testing.T) {
	ctx := context.Background()
	testingHostAndPort, teardown := startTestContainer(t)
	defer teardown()

	logs := executor.MakeLogs(false, false, nil)
	connector, err := executor.NewConnector("testdata/test_ssh_key", time.Second*10, logs)
	require.NoError(t, err)
	conf, err := config.New("testdata/conf.yml", nil, nil)
	require.NoError(t, err)

	p := Process{
		Concurrency: 1,
		Connector:   connector,
		Playbook:    conf,
		Logs:        logs,
	}

	t.Run("on_exit called on script completion", func(t *testing.T) {
		var buf bytes.Buffer
		log.SetOutput(&buf)

		_, err = p.Run(ctx, "with_onexit", testingHostAndPort)
		require.NoError(t, err)
		t.Log(buf.String())
		require.Contains(t, buf.String(), "> file content")
		require.Contains(t, buf.String(), "> on exit called. task: with_onexit")
		require.Contains(t, buf.String(), "> /bin/sh -c 'ls -la /tmp/file.txt'")
	})

	t.Run("on_exit called on script failed", func(t *testing.T) {
		var buf bytes.Buffer
		log.SetOutput(&buf)

		_, err = p.Run(ctx, "with_onexit_failed", testingHostAndPort)
		require.Error(t, err)
		t.Log(buf.String())
		require.Contains(t, buf.String(), "> on exit called on failed. task: with_onexit_failed")
	})

	t.Run("on_exit called on copy completion", func(t *testing.T) {
		var buf bytes.Buffer
		log.SetOutput(&buf)

		_, err = p.Run(ctx, "with_onexit_copy", testingHostAndPort)
		require.NoError(t, err)
		t.Log(buf.String())
		require.Contains(t, buf.String(), "> on exit called for copy. task: with_onexit_copy")
		require.Contains(t, buf.String(), "> removed '/tmp/conf-blah.yml'")
	})
}

// shellByNameCases have commands that zsh runs in another way, as it doesn't split $L, and that fish can't read
var shellByNameCases = []struct{ name, cmds, want string }{
	{name: "script one line", cmds: `{script: 'L="a b"; for i in $L; do echo "[$i]" >> OUT; done'}`, want: "[a] [b]"},
	{name: "script two lines", cmds: `{script: "L='a b'\nfor i in $L; do echo \"[$i]\" >> OUT; done"}`, want: "[a] [b]"},
	{name: "cond one line", cmds: `{script: "echo ran > OUT", cond: 'L="a b"; set -- $L; test $# = 2'}`, want: "ran"},
	{name: "cond two lines", cmds: `{script: "echo ran > OUT", cond: "L='a b'\nset -- $L; test $# = 2"}`, want: "ran"},
	{name: "wait one line", want: "ran",
		cmds: `{wait: {cmd: 'L="a b"; set -- $L; test $# = 2', timeout: 1s, interval: 10ms}}, {script: "echo ran > OUT"}`},
	{name: "wait two lines", want: "ran",
		cmds: `{wait: {cmd: "L='a b'\nset -- $L; test $# = 2", timeout: 1s, interval: 10ms}}, {script: "echo ran > OUT"}`},
}

func runShellByName(t *testing.T, p Process, key, shell, target, cmds string) {
	t.Helper()
	body, overrides := "", &config.Overrides{}
	if key == "--shell" {
		overrides.SSHShell, p.SSHShell = shell, shell
	} else {
		body = fmt.Sprintf("%s: %s\n", key, shell)
	}
	body += fmt.Sprintf("user: test\ntasks: [{name: t1, options: {local: %v}, commands: [%s]}]\n", key == "local_shell", cmds)
	pbFile := filepath.Join(t.TempDir(), "spot.yml")
	require.NoError(t, os.WriteFile(pbFile, []byte(body), 0o600))
	pbook, err := config.New(pbFile, overrides, nil)
	require.NoError(t, err)

	p.Concurrency, p.Playbook, p.Logs = 1, pbook, executor.MakeLogs(false, true, nil)
	_, err = p.Run(t.Context(), "t1", target)
	require.NoError(t, err)
}

func TestProcess_RunShellByNameLocal(t *testing.T) {
	for _, envShell := range []string{"zsh", "fish"} {
		for _, shell := range []string{"sh", "bash"} {
			for _, key := range []string{"local_shell", "--shell"} {
				for _, tt := range shellByNameCases {
					t.Run(fmt.Sprintf("SHELL=%s, %s %s, %s", envShell, key, shell, tt.name), func(t *testing.T) {
						path, err := exec.LookPath(envShell)
						if err != nil {
							t.Skipf("%s is not installed", envShell)
						}
						t.Setenv("SHELL", path)
						out := filepath.Join(t.TempDir(), "out")
						runShellByName(t, Process{Local: key == "--shell"}, key, shell, "localhost", strings.ReplaceAll(tt.cmds, "OUT", out))
						res, err := os.ReadFile(out)
						require.NoError(t, err)
						require.Equal(t, tt.want, strings.Join(strings.Fields(string(res)), " "))
					})
				}
			}
		}
	}

	t.Run("no local_shell, command starts with sh -c", func(t *testing.T) {
		t.Setenv("SHELL", "/bin/bash")
		out := filepath.Join(t.TempDir(), "out")
		runShellByName(t, Process{}, "local_shell", `""`, "localhost", `{script: "sh -c true; echo $0 > `+out+`"}`)
		res, err := os.ReadFile(out)
		require.NoError(t, err)
		require.Equal(t, "/bin/bash\n", string(res))
	})
}

func TestProcess_RunShellByNameSSH(t *testing.T) {
	hostAndPort, teardown := startTestContainer(t)
	defer teardown()
	connector, err := executor.NewConnector("testdata/test_ssh_key", time.Second*10, executor.MakeLogs(false, true, nil))
	require.NoError(t, err)
	remote, err := connector.Connect(t.Context(), hostAndPort, "", "test")
	require.NoError(t, err)
	defer remote.Close()

	for _, shell := range []string{"sh", "bash"} {
		for _, key := range []string{"ssh_shell", "--shell"} {
			for _, tt := range shellByNameCases {
				t.Run(fmt.Sprintf("%s %s, %s", key, shell, tt.name), func(t *testing.T) {
					_, err := remote.Run(t.Context(), "rm -f /tmp/out", nil)
					require.NoError(t, err)
					runShellByName(t, Process{Connector: connector}, key, shell, hostAndPort, strings.ReplaceAll(tt.cmds, "OUT", "/tmp/out"))
					res, err := remote.Run(t.Context(), "cat /tmp/out", nil)
					require.NoError(t, err)
					require.Equal(t, tt.want, strings.Join(res, " "))
				})
			}
		}
	}
}

func TestProcess_RunOnExitWithCond(t *testing.T) {
	const onExit = `on_exit: "echo cleanup >> OUT"`
	const next = `, {script: "echo next >> OUT"}`
	const files = `{script: "touch OUT.src; mkdir OUT.dir"}, `
	tbl := []struct{ name, cmds, want, err string }{
		{name: "script made cond false", cmds: `{script: "echo ran >> OUT", cond: "! test -f OUT", ` + onExit + `}`, want: "ran\ncleanup"},
		{name: "echo made cond false", cmds: `{echo: "$(echo ran >> OUT)", cond: "! test -f OUT", ` + onExit + `}`, want: "ran\ncleanup"},
		{name: "line made cond false", want: "a\nb\ncleanup",
			cmds: `{script: "echo a > OUT"}, {line: {file: OUT, match: b, append: b}, cond: "! grep -q b OUT", ` + onExit + `}`},
		{name: "later command made cond false", cmds: `{script: "true", cond: "! test -f OUT", ` + onExit + `}` + next, want: "next\ncleanup"},
		{name: "failed command made cond false", want: "ran\ncleanup", err: "can't run script",
			cmds: `{script: "echo ran >> OUT; false", cond: "! test -f OUT", ` + onExit + `}` + next},
		{name: "ignored error of a command that made cond false", want: "ran\nnext\ncleanup",
			cmds: `{script: "echo ran >> OUT; false", cond: "! test -f OUT", options: {ignore_errors: true}, ` + onExit + `}` + next},
		{name: "skipped script with cond true later", want: "next",
			cmds: `{script: "echo ran >> OUT", cond: "test -f OUT", ` + onExit + `}` + next},
		{name: "skipped echo with cond true later", cmds: `{echo: "hi", cond: "test -f OUT", ` + onExit + `}` + next, want: "next"},
		{name: "skipped line with cond true later", want: "next",
			cmds: `{line: {file: OUT, match: a, delete: true}, cond: "test -f OUT", ` + onExit + `}` + next},
		{name: "blank cond", cmds: `{script: "echo ran >> OUT", cond: "$E", env: {E: ""}, ` + onExit + `}`, err: "empty command"},
		{name: "env loop with cond true at the end", want: "cleanup", err: "env values refer to each other",
			cmds: `{script: "echo ran >> OUT", cond: "! test -f OUT", env: {A: x$B, B: y$A}, ` + onExit + `}`},
		{name: "env loop with cond false at the end", err: "env values refer to each other",
			cmds: `{script: "echo ran >> OUT", cond: "test -f OUT", env: {A: x$B, B: y$A}, ` + onExit + `}`},
		{name: "copy with cond true at the end", want: "next\ncleanup",
			cmds: files + `{copy: {src: OUT.src, dst: OUT.dst}, cond: "test -f OUT", ` + onExit + `}` + next},
		{name: "copy with cond false at the end", want: "next",
			cmds: files + `{copy: {src: OUT.src, dst: OUT.dst}, cond: "! test -f OUT", ` + onExit + `}` + next},
		{name: "sync with cond true at the end", want: "next\ncleanup",
			cmds: files + `{sync: {src: OUT.dir, dst: OUT.dst}, cond: "test -f OUT", ` + onExit + `}` + next},
		{name: "sync with cond false at the end", want: "next",
			cmds: files + `{sync: {src: OUT.dir, dst: OUT.dst}, cond: "! test -f OUT", ` + onExit + `}` + next},
		{name: "delete with cond true at the end", want: "next\ncleanup",
			cmds: files + `{delete: {path: OUT.src}, cond: "test -f OUT", ` + onExit + `}` + next},
		{name: "delete with cond false at the end", want: "next",
			cmds: files + `{delete: {path: OUT.src}, cond: "! test -f OUT", ` + onExit + `}` + next},
		{name: "wait with cond true at the end", want: "next\ncleanup",
			cmds: files + `{wait: {cmd: "true", timeout: 5s, interval: 10ms}, cond: "test -f OUT", ` + onExit + `}` + next},
		{name: "wait with cond false at the end", want: "next",
			cmds: files + `{wait: {cmd: "true", timeout: 5s, interval: 10ms}, cond: "! test -f OUT", ` + onExit + `}` + next},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("SHELL", "/bin/sh")
			dir := t.TempDir()
			out, pbFile := filepath.Join(dir, "out"), filepath.Join(dir, "spot.yml")
			body := "tasks: [{name: t1, commands: [" + strings.ReplaceAll(tt.cmds, "OUT", out) + "]}]\n"
			require.NoError(t, os.WriteFile(pbFile, []byte(body), 0o600))
			pbook, err := config.New(pbFile, nil, nil)
			require.NoError(t, err)
			p := Process{Concurrency: 1, Playbook: pbook, Local: true, Logs: executor.MakeLogs(false, true, nil)}

			_, err = p.Run(t.Context(), "t1", "localhost")
			if tt.err != "" {
				require.ErrorContains(t, err, tt.err)
			} else {
				require.NoError(t, err)
			}
			if tt.want == "" {
				require.NoFileExists(t, out)
				return
			}
			res, err := os.ReadFile(out)
			require.NoError(t, err)
			require.Equal(t, tt.want+"\n", string(res))
		})
	}
}

func TestProcess_RunOnExitWithTemplatedRegister(t *testing.T) {
	tbl := []struct{ name, register, want, err string }{
		{name: "command name", register: "R_{SPOT_COMMAND}", want: "exit\n"},
		{name: "invalid name", register: "R_{BAD}", err: "can't set variable"},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			out, pbFile := filepath.Join(dir, "out"), filepath.Join(dir, "spot.yml")
			body := fmt.Sprintf(`tasks: [{name: t1, commands: [{name: deploy, script: "R_deploy=v", register: ["%s"], `+
				`env: {BAD: "x; echo ran >> %s; #"}, on_exit: "echo exit >> %s"}]}]`, tt.register, out, out)
			require.NoError(t, os.WriteFile(pbFile, []byte(body), 0o600))
			pbook, err := config.New(pbFile, nil, nil)
			require.NoError(t, err)
			p := Process{Concurrency: 1, Playbook: pbook, Local: true, Logs: executor.MakeLogs(false, true, nil)}

			resp, err := p.Run(t.Context(), "t1", "localhost")
			if tt.err != "" {
				require.ErrorContains(t, err, tt.err)
				assert.NoFileExists(t, out)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "v", resp.Registered["R_deploy"])
			res, err := os.ReadFile(out)
			require.NoError(t, err)
			assert.Equal(t, tt.want, string(res))
		})
	}
}

func TestProcess_RunOnExitFailed(t *testing.T) {
	const next = `, {name: c2, script: "echo next >> OUT", on_exit: "echo cleanup >> OUT"}`
	tbl := []struct {
		name, cmds, want, err string
		reported              []string
	}{
		{name: "fails the task", cmds: `{name: c1, script: "true", on_exit: "exit 3"}` + next, want: "next\ncleanup\non_error",
			err:      `failed command "on exit for c1" on host localhost:0 (localhost): can't run script on localhost:0: exit status 3`,
			reported: []string{"c1"}},
		{name: "first error returned", cmds: `{name: c1, script: "true", on_exit: "exit 3"}, {name: c2, script: "true", on_exit: "exit 4"}`,
			want: "on_error", err: "exit status 3", reported: []string{"c1", "c2"}},
		{name: "command error kept", cmds: `{name: c1, script: "true", on_exit: "exit 3"}, {name: c2, script: "exit 4"}, {name: c3, script: "echo next >> OUT"}`,
			want: "on_error", err: `failed command "c2" on host localhost:0 (localhost): can't run script on localhost:0: exit status 4`,
			reported: []string{"c1"}},
		{name: "ignored error", cmds: `{name: c1, script: "true", on_exit: "exit 3", options: {ignore_errors: true}}` + next, want: "next\ncleanup",
			reported: []string{"c1"}},
		{name: "error handled in on_exit", cmds: `{name: c1, script: "true", on_exit: "(exit 3) || true"}` + next, want: "next\ncleanup"},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("SHELL", "/bin/sh")
			dir := t.TempDir()
			out, pbFile := filepath.Join(dir, "out"), filepath.Join(dir, "spot.yml")
			body := strings.ReplaceAll(`tasks: [{name: t1, on_error: "echo on_error >> OUT", commands: [`+tt.cmds+"]}]\n", "OUT", out)
			require.NoError(t, os.WriteFile(pbFile, []byte(body), 0o600))
			pbook, err := config.New(pbFile, nil, nil)
			require.NoError(t, err)

			stdout := captureStdOut(t, func() {
				p := Process{Concurrency: 1, Playbook: pbook, Local: true, Logs: executor.MakeLogs(false, true, nil)}
				_, err = p.Run(t.Context(), "t1", "localhost")
			})
			if tt.err != "" {
				require.ErrorContains(t, err, tt.err)
				assert.NotContains(t, stdout, `completed task "t1"`)
			} else {
				require.NoError(t, err)
				assert.Contains(t, stdout, `completed task "t1"`)
			}
			assert.Equal(t, len(tt.reported), strings.Count(stdout, "failed on-exit command"))
			for _, name := range tt.reported {
				assert.Contains(t, stdout, fmt.Sprintf("failed on-exit command %q", "on exit for "+name))
			}
			res, err := os.ReadFile(out)
			require.NoError(t, err)
			require.Equal(t, tt.want+"\n", string(res))
		})
	}
}

func TestProcess_RunTaskWithWait(t *testing.T) {
	ctx := context.Background()
	testingHostAndPort, teardown := startTestContainer(t)
	defer teardown()

	logs := executor.MakeLogs(false, false, nil)
	connector, err := executor.NewConnector("testdata/test_ssh_key", time.Second*10, logs)
	require.NoError(t, err)
	conf, err := config.New("testdata/conf.yml", nil, nil)
	require.NoError(t, err)

	p := Process{
		Concurrency: 1,
		Connector:   connector,
		Playbook:    conf,
		Logs:        logs,
	}

	var buf bytes.Buffer
	log.SetOutput(&buf)

	_, err = p.Run(ctx, "with_wait", testingHostAndPort)
	require.NoError(t, err)
	assert.Contains(t, buf.String(), "wait done")
}

func Test_shouldRunCmd(t *testing.T) {
	testCases := []struct {
		name     string
		cmd      config.Cmd
		hostName string
		hostAddr string
		only     []string
		skip     []string
		expected bool
	}{
		{
			name:     "with no restrictions",
			cmd:      config.Cmd{Name: "echo"},
			hostName: "host1",
			hostAddr: "192.168.1.1",
			only:     []string{},
			skip:     []string{},
			expected: true,
		},
		{
			name:     "with hostname restriction",
			cmd:      config.Cmd{Name: "echo", Options: config.CmdOptions{OnlyOn: []string{"host1"}}},
			hostName: "host1",
			hostAddr: "192.168.1.1",
			only:     []string{},
			skip:     []string{},
			expected: true,
		},
		{
			name:     "with ip address restriction",
			cmd:      config.Cmd{Name: "echo", Options: config.CmdOptions{OnlyOn: []string{"192.168.1.1"}}},
			hostName: "host1",
			hostAddr: "192.168.1.1",
			only:     []string{},
			skip:     []string{},
			expected: true,
		},
		{
			name:     "with excluded hostname restriction",
			cmd:      config.Cmd{Name: "echo", Options: config.CmdOptions{OnlyOn: []string{"!host1"}}},
			hostName: "host1",
			hostAddr: "192.168.1.1",
			only:     []string{},
			skip:     []string{},
			expected: false,
		},
		{
			name:     "with excluded ip address restriction",
			cmd:      config.Cmd{Name: "echo", Options: config.CmdOptions{OnlyOn: []string{"!192.168.1.1"}}},
			hostName: "host1",
			hostAddr: "192.168.1.1",
			only:     []string{},
			skip:     []string{},
			expected: false,
		},
		{
			name:     "in only list",
			cmd:      config.Cmd{Name: "echo"},
			hostName: "host1",
			hostAddr: "192.168.1.1",
			only:     []string{"echo"},
			skip:     []string{},
			expected: true,
		},
		{
			name:     "not in only list",
			cmd:      config.Cmd{Name: "echo"},
			hostName: "host1",
			hostAddr: "192.168.1.1",
			only:     []string{"ls"},
			skip:     []string{},
			expected: false,
		},
		{
			name:     "in skip list",
			cmd:      config.Cmd{Name: "echo"},
			hostName: "host1",
			hostAddr: "192.168.1.1",
			only:     []string{},
			skip:     []string{"echo"},
			expected: false,
		},
		{
			name:     "not in skip list",
			cmd:      config.Cmd{Name: "echo"},
			hostName: "host1",
			hostAddr: "192.168.1.1",
			only:     []string{},
			skip:     []string{"ls"},
			expected: true,
		},
		{
			name:     "with noauto option and not in only list",
			cmd:      config.Cmd{Name: "echo", Options: config.CmdOptions{NoAuto: true}},
			hostName: "host1",
			hostAddr: "192.168.1.1",
			only:     []string{},
			skip:     []string{},
			expected: false,
		},
		{
			name:     "with noauto option and in only list",
			cmd:      config.Cmd{Name: "echo", Options: config.CmdOptions{NoAuto: true}},
			hostName: "host1",
			hostAddr: "192.168.1.1",
			only:     []string{"echo"},
			skip:     []string{},
			expected: true,
		},
		{
			name:     "with multiple hostname restrictions",
			cmd:      config.Cmd{Name: "echo", Options: config.CmdOptions{OnlyOn: []string{"host1", "host2"}}},
			hostName: "host1",
			hostAddr: "192.168.1.1",
			only:     []string{},
			skip:     []string{},
			expected: true,
		},
		{
			name:     "with multiple ip address restrictions",
			cmd:      config.Cmd{Name: "echo", Options: config.CmdOptions{OnlyOn: []string{"192.168.1.1", "192.168.1.2"}}},
			hostName: "host1",
			hostAddr: "192.168.1.1",
			only:     []string{},
			skip:     []string{},
			expected: true,
		},
		{
			name:     "with excluded and included hostname restrictions",
			cmd:      config.Cmd{Name: "echo", Options: config.CmdOptions{OnlyOn: []string{"!host1", "host2"}}},
			hostName: "host1",
			hostAddr: "192.168.1.1",
			only:     []string{},
			skip:     []string{},
			expected: false,
		},
		{
			name:     "exclusion-only list allows non-excluded host",
			cmd:      config.Cmd{Name: "echo", Options: config.CmdOptions{OnlyOn: []string{"!host1", "!host2"}}},
			hostName: "host3",
			hostAddr: "192.168.1.3",
			only:     []string{},
			skip:     []string{},
			expected: true,
		},
		{
			name:     "exclusion-only list skips excluded host",
			cmd:      config.Cmd{Name: "echo", Options: config.CmdOptions{OnlyOn: []string{"!host1", "!host2"}}},
			hostName: "host2",
			hostAddr: "192.168.1.2",
			only:     []string{},
			skip:     []string{},
			expected: false,
		},
		{
			name:     "bare ip address matches host:port address",
			cmd:      config.Cmd{Name: "echo", Options: config.CmdOptions{OnlyOn: []string{"192.168.1.1"}}},
			hostName: "",
			hostAddr: "192.168.1.1:22",
			only:     []string{},
			skip:     []string{},
			expected: true,
		},
		{
			name:     "bare ip exclusion matches host:port address",
			cmd:      config.Cmd{Name: "echo", Options: config.CmdOptions{OnlyOn: []string{"!192.168.1.1"}}},
			hostName: "",
			hostAddr: "192.168.1.1:22",
			only:     []string{},
			skip:     []string{},
			expected: false,
		},
		{
			name:     "host:port address not matching different bare ip",
			cmd:      config.Cmd{Name: "echo", Options: config.CmdOptions{OnlyOn: []string{"192.168.1.2"}}},
			hostName: "",
			hostAddr: "192.168.1.1:22",
			only:     []string{},
			skip:     []string{},
			expected: false,
		},
		{
			name:     "mixed list, host matching neither inclusion nor exclusion",
			cmd:      config.Cmd{Name: "echo", Options: config.CmdOptions{OnlyOn: []string{"!host1", "host2"}}},
			hostName: "host3",
			hostAddr: "192.168.1.3",
			only:     []string{},
			skip:     []string{},
			expected: false,
		},
		{
			name:     "bare ip does not match different port on same host",
			cmd:      config.Cmd{Name: "echo", Options: config.CmdOptions{OnlyOn: []string{"1.2.3.4:22"}}},
			hostName: "",
			hostAddr: "1.2.3.4:2222",
			only:     []string{},
			skip:     []string{},
			expected: false,
		},
		{
			name:     "exclusion wins over inclusion, inclusion first",
			cmd:      config.Cmd{Name: "echo", Options: config.CmdOptions{OnlyOn: []string{"host1", "!host1"}}},
			hostName: "host1",
			hostAddr: "192.168.1.1",
			only:     []string{},
			skip:     []string{},
			expected: false,
		},
		{
			name:     "exclusion wins over inclusion, exclusion first",
			cmd:      config.Cmd{Name: "echo", Options: config.CmdOptions{OnlyOn: []string{"!host1", "host1"}}},
			hostName: "host1",
			hostAddr: "192.168.1.1",
			only:     []string{},
			skip:     []string{},
			expected: false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			p := &Process{Only: tc.only, Skip: tc.skip}
			assert.Equal(t, tc.expected, p.shouldRunCmd(tc.cmd, tc.hostName, tc.hostAddr))
		})
	}
}

func TestGen(t *testing.T) {
	mockPbook := &mocks.PlaybookMock{
		TargetHostsFunc: func(string) ([]config.Destination, error) {
			return []config.Destination{
				{Name: "test1", Host: "host1", Port: 8080, User: "user1", Tags: []string{"tag1", "tag2"}},
				{Name: "test2", Host: "host2", Port: 8081, User: "user2", Tags: []string{"tag3", "tag4"}},
			}, nil
		},
	}

	testCases := []struct {
		name      string
		target    string
		tmplInput string
		wantErr   bool
		want      string
	}{
		{
			name:      "single field",
			target:    "test",
			tmplInput: `{{range .}}{{.Name}}{{end}}`,
			wantErr:   false,
			want:      "test1test2",
		},
		{
			name:      "multiple fields",
			target:    "test",
			tmplInput: `{{range .}}{{.Name}}, {{.Host}}, {{.Port}}, {{.User}}{{end}}`,
			wantErr:   false,
			want:      "test1, host1, 8080, user1test2, host2, 8081, user2",
		},
		{
			name:      "invalid template",
			target:    "test",
			tmplInput: `{{range .}{.Name}}{{end}}`,
			wantErr:   true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			p := &Process{
				Playbook: mockPbook,
			}

			tmplRdr := bytes.NewBufferString(tc.tmplInput)
			respWr := &bytes.Buffer{}

			err := p.Gen([]string{tc.target}, tmplRdr, respWr)
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tc.want, respWr.String())
			}
		})
	}
}

// TestRegisteredVarTemplateSubstitution tests the template substitution in register variables
func TestRegisteredVarTemplateSubstitution(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}

	ctx := context.Background()
	testingHostAndPort, teardown := startTestContainer(t)
	defer teardown()

	// capture log output to verify test results
	var buf bytes.Buffer
	log.SetOutput(io.MultiWriter(&buf, os.Stdout))
	defer log.SetOutput(os.Stdout)

	// initialize test components
	logs := executor.MakeLogs(false, false, nil)
	connector, err := executor.NewConnector("testdata/test_ssh_key", time.Second*10, logs)
	require.NoError(t, err)

	conf, err := config.New("testdata/register_templates.yml", nil, nil)
	require.NoError(t, err)

	// run the task with template variables in register
	p := Process{
		Concurrency: 1,
		Connector:   connector,
		Playbook:    conf,
		Logs:        logs,
		Verbose:     true,
	}

	// create a custom Playbook mock to verify UpdateRegisteredVars is called
	var calledWithVars map[string]string
	playMock := &mocks.PlaybookMock{
		AllTasksFunc: conf.AllTasks,
		TaskFunc: func(name string) (*config.Task, error) {
			return conf.Task(name)
		},
		TargetHostsFunc: func(name string) ([]config.Destination, error) {
			return conf.TargetHosts(name)
		},
		AllSecretValuesFunc:    conf.AllSecretValues,
		UpdateTasksTargetsFunc: conf.UpdateTasksTargets,
		UpdateRegisteredVarsFunc: func(vars map[string]string) {
			calledWithVars = vars
			conf.UpdateRegisteredVars(vars)
		},
	}

	// use testingHostAndPort as target to match docker test container
	p.Playbook = playMock
	res, err := p.Run(ctx, "register_with_template_vars", testingHostAndPort)
	require.NoError(t, err)

	// print out what's in the registered variables
	t.Logf("Registered variables: %+v", res.Registered)
	t.Logf("UpdateRegisteredVars called with: %+v", calledWithVars)

	// manually update registered variables on the playbook (mimicking what cmd/spot/main.go does)
	playMock.UpdateRegisteredVars(res.Registered)

	// verify the regular variable registration works
	assert.Contains(t, res.Registered, "STATIC_VAR")
	assert.Equal(t, "static-test", res.Registered["STATIC_VAR"])

	// check VAR_{SPOT_REMOTE_ADDR} -> VAR_[actual IP address]
	host := "localhost" // we know this is the hostname from our test config
	varHostKey := "VAR_" + host
	assert.Contains(t, res.Registered, varHostKey, "Host-specific variable not found")
	assert.Equal(t, "host-specific-value", res.Registered[varHostKey])

	// check second template substitution HOST_{SPOT_REMOTE_NAME} -> HOST_localhost
	assert.Contains(t, res.Registered, "HOST_localhost", "Host name template variable not found")
	assert.Equal(t, "hostname-specific-value", res.Registered["HOST_localhost"])

	// check template substitution with user CMD_{SPOT_REMOTE_USER} -> CMD_test
	assert.Contains(t, res.Registered, "CMD_test", "User template variable not found")
	assert.Equal(t, "command-template-value", res.Registered["CMD_test"])

	// check dynamic variable substitution DYNAMIC_{DYNAMIC_VAR} -> DYNAMIC_mydynamic
	assert.Contains(t, res.Registered, "DYNAMIC_mydynamic", "Dynamic variable not found")
	assert.Equal(t, "dynamic-test-value", res.Registered["DYNAMIC_mydynamic"])

	// verify we have logs showing successful execution
	logContent := buf.String()
	assert.Contains(t, logContent, "SUCCESS: All variables are correctly registered and accessible")

	// now run the second task to verify propagation of variables between tasks
	buf.Reset() // clear the log buffer

	// run the second task to verify variable propagation
	_, err = p.Run(ctx, "verify_variable_propagation", testingHostAndPort)
	require.NoError(t, err, "Second task should pass as variables are propagated")

	// verify the expected success message
	logContent = buf.String()
	assert.Contains(t, logContent, "SUCCESS: All variables are correctly propagated between tasks",
		"Variables should propagate between tasks")
}

func TestProcess_RunBcryptPassword(t *testing.T) {
	ctx := context.Background()
	testingHostAndPort, teardown := startTestContainer(t)
	defer teardown()

	logs := executor.MakeLogs(false, false, nil)
	connector, err := executor.NewConnector("testdata/test_ssh_key", time.Second*10, logs)
	require.NoError(t, err)

	conf, err := config.New("testdata/conf-bcrypt.yml", nil, nil)
	require.NoError(t, err)

	t.Run("auto export case", func(t *testing.T) {
		var buf bytes.Buffer
		log.SetOutput(io.MultiWriter(&buf, os.Stdout))

		p := Process{
			Concurrency: 1,
			Connector:   connector,
			Playbook:    conf,
			Logs:        logs,
			Only:        []string{"export variable auto", "read variable auto"},
			Verbose:     true,
		}

		_, err := p.Run(ctx, "bcrypt_password_test", testingHostAndPort)
		logContent := buf.String()

		expectedBcrypt := "$2a$14$G.j2F3fm9wluTougUU52sOzePOvvpujjRrCoVp5qWVZ6qRJh58ISC"

		// check that export shows the correct value
		assert.Contains(t, logContent, "---- EXPORTED AUTO: "+expectedBcrypt, "Export should show correct bcrypt")

		// check that propagation preserves the value
		assert.Contains(t, logContent, "---- PROPAGATED AUTO: "+expectedBcrypt, "Propagation should preserve bcrypt")

		// the password should be preserved correctly
		require.NoError(t, err, "Command should succeed with preserved password")
		assert.Contains(t, logContent, "AUTO: Password preserved correctly", "Password should be preserved")
		assert.NotContains(t, logContent, "AUTO: Password corrupted!", "Password should not be corrupted")
	})
}

func TestProcess_pickCmdExecutor(t *testing.T) {
	logs := executor.MakeLogs(false, false, nil)

	t.Run("local mode forces local executor", func(t *testing.T) {
		p := Process{Local: true, Logs: logs}
		cmd := config.Cmd{Name: "test"}
		ec := execCmd{cmd: cmd, hostAddr: "remote.host", hostName: "remote"}

		result := p.pickCmdExecutor(cmd, ec, "remote.host", "remote")

		// verify executor is local even though host is remote
		assert.NotNil(t, result.exec)
		_, isLocal := result.exec.(*executor.Local)
		assert.True(t, isLocal, "should be local executor")
	})

	t.Run("local mode with dry run", func(t *testing.T) {
		p := Process{Local: true, Dry: true, Logs: logs}
		cmd := config.Cmd{Name: "test"}
		ec := execCmd{cmd: cmd, hostAddr: "remote.host", hostName: "remote"}

		result := p.pickCmdExecutor(cmd, ec, "remote.host", "remote")

		// verify executor is dry
		assert.NotNil(t, result.exec)
		_, isDry := result.exec.(*executor.Dry)
		assert.True(t, isDry, "should be dry executor")
	})

	t.Run("command local overrides even without global local", func(t *testing.T) {
		p := Process{Local: false, Logs: logs}
		cmd := config.Cmd{Name: "test", Options: config.CmdOptions{Local: true}}
		ec := execCmd{cmd: cmd, hostAddr: "remote.host", hostName: "remote"}

		result := p.pickCmdExecutor(cmd, ec, "remote.host", "remote")

		// verify executor is local
		assert.NotNil(t, result.exec)
		_, isLocal := result.exec.(*executor.Local)
		assert.True(t, isLocal, "should be local executor")
	})

	t.Run("no local flags returns original executor", func(t *testing.T) {
		p := Process{Local: false, Logs: logs}
		cmd := config.Cmd{Name: "test"}
		mockExec := &mocks.InterfaceMock{}
		ec := execCmd{cmd: cmd, hostAddr: "remote.host", hostName: "remote", exec: mockExec}

		result := p.pickCmdExecutor(cmd, ec, "remote.host", "remote")

		// verify executor unchanged
		assert.Equal(t, mockExec, result.exec)
	})
}

func TestProcess_Run_CommandCountAcrossHosts(t *testing.T) {
	// two local commands; the second only runs on host-b via only_on, so host-a runs 1 command and
	// host-b runs 2. host-a is index 0, so the old host-0-only count would report 1 - the fix reports 2.
	tsk := config.Task{Name: "t", Commands: []config.Cmd{
		{Name: "c1", Script: "echo one", Options: config.CmdOptions{Local: true}},
		{Name: "c2", Script: "echo two", Options: config.CmdOptions{Local: true, OnlyOn: []string{"host-b"}}},
	}}
	pbook := &mocks.PlaybookMock{
		TaskFunc: func(string) (*config.Task, error) { return &tsk, nil },
		TargetHostsFunc: func(string) ([]config.Destination, error) {
			return []config.Destination{
				{Host: "host-a", Name: "host-a", Port: 22},
				{Host: "host-b", Name: "host-b", Port: 22},
			}, nil
		},
	}
	p := &Process{Concurrency: 1, Playbook: pbook, Logs: executor.MakeLogs(false, false, nil)}
	res, err := p.Run(context.Background(), "t", "all")
	require.NoError(t, err)
	assert.Equal(t, 2, res.Hosts)
	assert.Equal(t, 2, res.Commands, "should report the fuller host's command count, not host 0's")
}

func startTestContainer(t *testing.T) (hostAndPort string, teardown func()) {
	return startTestContainerWithCustomUser(t, "test")
}

func startTestContainerWithCustomUser(t *testing.T, user string) (hostAndPort string, teardown func()) {
	ctx := context.Background()
	pubKey, err := os.ReadFile("testdata/test_ssh_key.pub")
	require.NoError(t, err)

	req := testcontainers.ContainerRequest{
		Image:              "lscr.io/linuxserver/openssh-server:latest",
		ExposedPorts:       []string{"2222/tcp"},
		HostConfigModifier: testport.Bind(t, "2222/tcp"),
		WaitingFor:         wait.ForAll(wait.NewLogStrategy("done."), wait.ForMappedPort("2222/tcp")).WithDeadline(time.Second * 60),
		Env: map[string]string{
			"PUBLIC_KEY":  string(pubKey),
			"USER_NAME":   user,
			"TZ":          "Etc/UTC",
			"SUDO_ACCESS": "true",
		},
	}
	container, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: req,
		Started:          true,
	})
	require.NoError(t, err)

	host, err := container.Host(ctx)
	require.NoError(t, err)

	port, err := container.MappedPort(ctx, "2222")
	require.NoError(t, err)

	return fmt.Sprintf("%s:%s", host, port.Port()), func() { container.Terminate(ctx) }
}

// captureStdOut captures the output of a function that writes to stdout.
func captureStdOut(t *testing.T, f func()) string {
	t.Helper()

	old := os.Stdout
	r, w, err := os.Pipe()
	require.NoError(t, err)
	os.Stdout = w

	f()

	w.Close()
	os.Stdout = old

	var buf bytes.Buffer
	io.Copy(&buf, r)
	return buf.String()
}
