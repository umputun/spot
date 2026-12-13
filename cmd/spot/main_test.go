package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jessevdk/go-flags"
	"github.com/pkg/sftp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/umputun/spot/internal/testport"
	"github.com/umputun/spot/pkg/config"
	"github.com/umputun/spot/pkg/runner/mocks"
	"github.com/umputun/spot/pkg/secrets"
)

func Test_main(t *testing.T) {
	hostAndPort, teardown := startTestContainer(t)
	defer teardown()

	t.Run("with system shell set", func(*testing.T) {
		args := []string{"spot", "--dbg", "--playbook=testdata/conf-local.yml", "--user=test",
			"--key=testdata/test_ssh_key", "--target=" + hostAndPort, "-vv"}
		os.Args = args
		main()
	})

	t.Run("with system shell not set", func(t *testing.T) {
		args := []string{"spot", "--dbg", "--playbook=testdata/conf-local.yml", "--user=test",
			"--key=testdata/test_ssh_key", "--target=" + hostAndPort, "--verbose"}
		os.Args = args
		err := os.Setenv("SHELL", "")
		require.NoError(t, err)
		main()
	})

	t.Run("with system shell set, without verbose and debug", func(*testing.T) {
		args := []string{"spot", "--playbook=testdata/conf-local.yml", "--user=test",
			"--key=testdata/test_ssh_key", "--target=" + hostAndPort}
		os.Args = args
		main()
	})

}

func Test_runCompleted(t *testing.T) {
	hostAndPort, teardown := startTestContainer(t)
	defer teardown()

	t.Run("normal run", func(t *testing.T) {
		opts := options{
			SSHUser:      "test",
			SSHKey:       "testdata/test_ssh_key",
			PlaybookFile: "testdata/conf.yml",
			TaskNames:    []string{"task1"},
			Targets:      []string{hostAndPort},
			Only:         []string{"wait"},
			SecretsProvider: SecretsProvider{
				Provider: "spot",
				Conn:     "testdata/test-secrets.db",
				Key:      "1234567890",
			},
			Dbg: true,
		}
		st := time.Now()
		logOut := captureStdout(func() {
			err := run(opts)
			require.NoError(t, err)
		})
		t.Log("out\n", logOut)
		assert.GreaterOrEqual(t, time.Since(st), 1*time.Second)
	})

	t.Run("normal run with secrets", func(t *testing.T) {
		opts := options{
			SSHUser:      "test",
			SSHKey:       "testdata/test_ssh_key",
			PlaybookFile: "testdata/conf.yml",
			TaskNames:    []string{"task1"},
			Targets:      []string{hostAndPort},
			Only:         []string{"copy configuration", "some command"},
			SecretsProvider: SecretsProvider{
				Provider: "spot",
				Conn:     "testdata/test-secrets.db",
				Key:      "1234567890",
			},
			Dbg: true,
		}
		logOut := captureStdout(func() {
			err := run(opts)
			require.NoError(t, err)
		})
		t.Log("out\n", logOut)
		assert.Contains(t, logOut, "> secrets: **** ****")
		assert.Contains(t, logOut, "> secrets md5: a7ae287dce96d9dad168f42fb87518b2")
		assert.NotContains(t, logOut, "secval")
	})

	t.Run("dry run", func(t *testing.T) {
		opts := options{
			SSHUser:      "test",
			SSHKey:       "testdata/test_ssh_key",
			PlaybookFile: "testdata/conf.yml",
			TaskNames:    []string{"task1"},
			Targets:      []string{hostAndPort},
			Only:         []string{"wait"},
			Dry:          true,
			SecretsProvider: SecretsProvider{
				Provider: "spot",
				Conn:     "testdata/test-secrets.db",
				Key:      "1234567890",
			},
			Dbg: true,
		}
		st := time.Now()
		logOut := captureStdout(func() {
			err := run(opts)
			require.NoError(t, err)
		})
		t.Log("out\n", logOut)
		assert.Less(t, time.Since(st), 3*time.Second)
		assert.NotContains(t, logOut, "secval")
	})

	t.Run("run with dynamic targets", func(t *testing.T) {
		opts := options{
			SSHUser:      "test",
			SSHKey:       "testdata/test_ssh_key",
			PlaybookFile: "testdata/conf-dynamic.yml",
			SecretsProvider: SecretsProvider{
				Provider: "spot",
				Conn:     "testdata/test-secrets.db",
				Key:      "1234567890",
			},
			Env: map[string]string{
				"hostAndPort": hostAndPort,
			},
			Dbg: true,
		}
		logOut := captureStdout(func() {
			err := run(opts)
			require.NoError(t, err)
		})
		t.Log("out\n", logOut)
	})

	t.Run("run with registered variables", func(t *testing.T) {
		opts := options{
			SSHUser:      "test",
			SSHKey:       "testdata/test_ssh_key",
			PlaybookFile: "testdata/conf.yml",
			TaskNames:    []string{"set_register_var", "use_register_var"},
			Targets:      []string{hostAndPort},
			SecretsProvider: SecretsProvider{
				Provider: "spot",
				Conn:     "testdata/test-secrets.db",
				Key:      "1234567890",
			},
			Dbg:     true,
			Verbose: []bool{true},
		}
		logOut := captureStdout(func() {
			err := run(opts)
			require.NoError(t, err)
		})
		t.Log("out\n", logOut)
		assert.Contains(t, logOut, " > setvar len=13")
		assert.Contains(t, logOut, " > len: 13")
	})
}

func Test_runCompletedSimplePlaybook(t *testing.T) {
	hostAndPort, teardown := startTestContainer(t)
	defer teardown()

	opts := options{
		SSHUser:      "test",
		SSHKey:       "testdata/test_ssh_key",
		PlaybookFile: "testdata/conf-simple.yml",
		Targets:      []string{hostAndPort},
		Only:         []string{"wait"},
		Dbg:          true,
	}
	st := time.Now()
	logOut := captureStdout(func() {
		err := run(opts)
		require.NoError(t, err)
	})
	t.Log("out\n", logOut)
	assert.GreaterOrEqual(t, time.Since(st), 1*time.Second)
}

func Test_runAdhoc(t *testing.T) {
	hostAndPort, teardown := startTestContainer(t)
	defer teardown()

	opts := options{
		SSHUser: "test",
		SSHKey:  "testdata/test_ssh_key",
		Targets: []string{hostAndPort},
		Dbg:     true,
	}
	opts.PositionalArgs.AdHocCmd = "echo hello"
	logOut := captureStdout(func() {
		err := run(opts)
		require.NoError(t, err)
	})
	t.Log("out\n", logOut)
}

func Test_runCompletedSeveralTasks(t *testing.T) {
	hostAndPort, teardown := startTestContainer(t)
	defer teardown()

	opts := options{
		SSHUser:      "test",
		SSHKey:       "testdata/test_ssh_key",
		PlaybookFile: "testdata/conf3.yml",
		TaskNames:    []string{"task1", "task2"},
		Targets:      []string{hostAndPort},
		Dbg:          true,
	}

	st := time.Now()
	logOut := captureStdout(func() {
		err := run(opts)
		require.NoError(t, err)
	})
	t.Log("out: ", logOut)
	assert.GreaterOrEqual(t, time.Since(st), 1*time.Second)
	assert.Contains(t, logOut, "task 1 command 1")
	assert.Contains(t, logOut, "task 2 command 1")
	assert.NotContains(t, logOut, "task 3 command 1")
}

func Test_runCompletedAllTasks(t *testing.T) {
	hostAndPort, teardown := startTestContainer(t)
	defer teardown()

	opts := options{
		SSHUser:      "test",
		SSHKey:       "testdata/test_ssh_key",
		PlaybookFile: "testdata/conf2.yml",
		Targets:      []string{hostAndPort},
		Dbg:          true,
	}

	st := time.Now()
	logOut := captureStdout(func() {
		err := run(opts)
		require.NoError(t, err)
	})
	t.Log("out: ", logOut)

	assert.GreaterOrEqual(t, time.Since(st), 1*time.Second)
	assert.Contains(t, logOut, "task1")
	assert.Contains(t, logOut, "task2")
	assert.Contains(t, logOut, "all good, 123")
	assert.Contains(t, logOut, "good command 2")
	assert.Contains(t, logOut, "all good, 123 - foo-val bar-val")

}

func Test_runCanceled(t *testing.T) {
	hostAndPort, teardown := startTestContainer(t)
	defer teardown()

	opts := options{
		SSHUser:      "test",
		SSHKey:       "testdata/test_ssh_key",
		PlaybookFile: "testdata/conf.yml",
		TaskNames:    []string{"task1"},
		Targets:      []string{hostAndPort},
		Only:         []string{"wait"},
		SecretsProvider: SecretsProvider{
			Provider: "spot",
			Conn:     "testdata/test-secrets.db",
			Key:      "1234567890",
		},
		Dbg: true,
	}
	setupLog(true)

	errCh := make(chan error, 1)
	go func() {
		err := run(opts)
		errCh <- err
	}()

	// give the command time to start executing
	time.Sleep(700 * time.Millisecond)

	// send interrupt signal
	p, _ := os.FindProcess(os.Getpid())
	p.Signal(os.Interrupt)

	// wait for the error with timeout
	select {
	case err := <-errCh:
		// accept cancellation-related errors
		if err != nil && (strings.Contains(err.Error(), "remote command exited") ||
			strings.Contains(err.Error(), "can't connect to") ||
			strings.Contains(err.Error(), "ssh: handshake failed") ||
			strings.Contains(err.Error(), "context canceled") ||
			strings.Contains(err.Error(), "canceled:")) {
			// test passes with any of these errors
			return
		}
		t.Errorf("unexpected error: %v", err)
	case <-time.After(5 * time.Second):
		t.Error("timeout waiting for cancellation")
	}
}

func Test_runSecretsFile(t *testing.T) {
	hostAndPort, teardown := startTestContainer(t)
	defer teardown()

	pemKey, err := os.ReadFile("testdata/test_ssh_key")
	require.NoError(t, err)
	signer, err := ssh.ParsePrivateKey(pemKey)
	require.NoError(t, err)
	var hostKey ssh.PublicKey
	client, err := ssh.Dial("tcp", hostAndPort, &ssh.ClientConfig{User: "test", Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			hostKey = key
			return nil
		}})
	require.NoError(t, err)
	defer client.Close()
	remote, err := sftp.NewClient(client)
	require.NoError(t, err)
	defer remote.Close()

	dir := t.TempDir()
	knownHosts, playbook, db := filepath.Join(dir, "known_hosts"), filepath.Join(dir, "spot.yml"), filepath.Join(dir, "secrets.db")
	require.NoError(t, os.WriteFile(knownHosts, []byte(knownhosts.Line([]string{hostAndPort}, hostKey)+"\n"), 0o600))
	require.NoError(t, os.WriteFile(playbook, []byte(`
tasks:
  - name: install
    commands:
      - name: secrets
        secrets_file:
          dst: /tmp/app.env
          format: compose
          vars:
            - {name: PASSWD, key: app/secrets/passwd}
            - {name: KEY_ID, key: app/secrets/aws, field: id}
`), 0o600))
	provider, err := secrets.NewInternalProvider(db, []byte("some-key"))
	require.NoError(t, err)

	makeOpts := func() options {
		return options{SSHUser: "test", SSHKey: "testdata/test_ssh_key", PlaybookFile: playbook, Targets: []string{hostAndPort},
			KnownHosts: &knownHosts, Verbose: []bool{true, true}, Dbg: true,
			SecretsProvider: SecretsProvider{Provider: "spot", Conn: db, Key: "some-key"}}
	}
	runSpot := func(t *testing.T, opts options) (out string, err error) {
		t.Helper()
		fh, err := os.Create(filepath.Join(t.TempDir(), "out"))
		require.NoError(t, err)
		stdout, stderr := os.Stdout, os.Stderr
		os.Stdout, os.Stderr = fh, fh
		runErr := run(opts)
		os.Stdout, os.Stderr = stdout, stderr
		setupLog(true)
		require.NoError(t, fh.Close())
		data, err := os.ReadFile(fh.Name())
		require.NoError(t, err)
		return string(data), runErr
	}
	readRemote := func(t *testing.T) string {
		t.Helper()
		info, err := remote.Stat("/tmp/app.env")
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode())
		fh, err := remote.Open("/tmp/app.env")
		require.NoError(t, err)
		defer fh.Close()
		data, err := io.ReadAll(fh)
		require.NoError(t, err)
		return string(data)
	}

	t.Run("installed", func(t *testing.T) {
		require.NoError(t, provider.Set("app/secrets/passwd", "first$marker"))
		require.NoError(t, provider.Set("app/secrets/aws", `{"id":"aws-marker","other":"other-marker"}`))
		out, err := runSpot(t, makeOpts())
		require.NoError(t, err)
		assert.Equal(t, "PASSWD=\"first\\$marker\"\nKEY_ID=\"aws-marker\"\n", readRemote(t))
		assert.Contains(t, out, "{secrets_file: /tmp/app.env, vars: 2}")
		assert.Contains(t, out, "install secrets file on")
		assert.NotContains(t, out, "marker")
	})

	t.Run("rotated value replaces the file", func(t *testing.T) {
		require.NoError(t, provider.Set("app/secrets/passwd", "second-marker"))
		out, err := runSpot(t, makeOpts())
		require.NoError(t, err)
		assert.Equal(t, "PASSWD=\"second-marker\"\nKEY_ID=\"aws-marker\"\n", readRemote(t))
		assert.NotContains(t, out, "marker")
	})

	t.Run("dry run keeps the file", func(t *testing.T) {
		require.NoError(t, provider.Set("app/secrets/passwd", "dry-marker"))
		opts := makeOpts()
		opts.Dry = true
		_, err := runSpot(t, opts)
		require.NoError(t, err)
		assert.Equal(t, "PASSWD=\"second-marker\"\nKEY_ID=\"aws-marker\"\n", readRemote(t))
	})

	t.Run("missing key keeps the file", func(t *testing.T) {
		require.NoError(t, provider.Set("app/secrets/passwd", "third-marker"))
		require.NoError(t, provider.Delete("app/secrets/aws"))
		out, err := runSpot(t, makeOpts())
		require.ErrorContains(t, err, `variable "KEY_ID", secret "app/secrets/aws": secret not found`)
		assert.Equal(t, "PASSWD=\"second-marker\"\nKEY_ID=\"aws-marker\"\n", readRemote(t))
		assert.NotContains(t, out, "marker")
		assert.NotContains(t, err.Error(), "marker")
	})

	t.Run("host not verified", func(t *testing.T) {
		opts := makeOpts()
		opts.KnownHosts = nil
		_, err := runSpot(t, opts)
		require.ErrorContains(t, err, "it requires --known-hosts")
		assert.Equal(t, "PASSWD=\"second-marker\"\nKEY_ID=\"aws-marker\"\n", readRemote(t))
	})

	staged, err := remote.Glob("/tmp/.spot-*")
	require.NoError(t, err)
	assert.Empty(t, staged)
}

func Test_runFailed(t *testing.T) {
	hostAndPort, teardown := startTestContainer(t)
	defer teardown()

	opts := options{
		SSHUser:      "test",
		SSHKey:       "testdata/test_ssh_key",
		PlaybookFile: "testdata/conf-local-failed.yml",
		TaskNames:    []string{"default"},
		Targets:      []string{hostAndPort},
	}
	setupLog(true)
	err := run(opts)
	assert.ErrorContains(t, err, `failed command "show content"`)
}

func Test_runNoConfig(t *testing.T) {
	opts := options{
		SSHUser:      "test",
		SSHKey:       "testdata/test_ssh_key",
		PlaybookFile: "testdata/conf-not-found.yml",
		TaskNames:    []string{"task1"},
		Targets:      []string{"localhost"},
		Only:         []string{"wait"},
	}
	setupLog(true)
	err := run(opts)
	require.ErrorContains(t, err, "can't get playbook \"testdata/conf-not-found.yml\"")
}

func Test_runGen_goTmplFile(t *testing.T) {
	outputFilename := filepath.Join(os.TempDir(), "test_gen_output.data")
	testCases := []struct {
		name string
		opts options
	}{{
		name: "generate output for a task",
		opts: options{
			SSHUser:      "test",
			SSHKey:       "testdata/test_ssh_key",
			PlaybookFile: "testdata/conf.yml",
			TaskNames:    []string{"task1"},
			Targets:      []string{"dev"},
			SecretsProvider: SecretsProvider{
				Provider: "spot",
				Conn:     "testdata/test-secrets.db",
				Key:      "1234567890",
			},
			Inventory:   "testdata/inventory.yml",
			GenEnable:   true,
			GenOutput:   outputFilename,
			GenTemplate: "testdata/gen.tmpl",
		}},
		{
			name: "generate output for multiple tasks",
			opts: options{
				SSHUser:      "test",
				SSHKey:       "testdata/test_ssh_key",
				PlaybookFile: "testdata/conf.yml",
				TaskNames:    []string{"task1", "failed_task"},
				Targets:      []string{"dev"},
				SecretsProvider: SecretsProvider{
					Provider: "spot",
					Conn:     "testdata/test-secrets.db",
					Key:      "1234567890",
				},
				Inventory:   "testdata/inventory.yml",
				GenEnable:   true,
				GenOutput:   outputFilename,
				GenTemplate: "testdata/gen.tmpl",
			},
		},
	}

	defer os.Remove(outputFilename)

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			os.Remove(tc.opts.GenOutput)

			setupLog(true)
			err := run(tc.opts)
			require.NoError(t, err)

			res, err := os.ReadFile(tc.opts.GenOutput)
			require.NoError(t, err)
			exp := "\n" + `"Name": "dev1", "Host": "dev1.umputun.dev", "Port": 22, "User": "test","Tags": []` + "\n" +
				`"Name": "dev2", "Host": "dev2.umputun.dev", "Port": 22, "User": "test","Tags": []`
			assert.Equal(t, exp, string(res), "expected output")
		})
	}
}

func Test_runGen_stdoutPipe(t *testing.T) {
	defer setupLog(true)
	opts := options{
		SSHUser:      "test",
		SSHKey:       "testdata/test_ssh_key",
		PlaybookFile: "testdata/conf.yml",
		TaskNames:    []string{"task1"},
		Targets:      []string{"dev"},
		SecretsProvider: SecretsProvider{
			Provider: "spot",
			Conn:     "testdata/test-secrets.db",
			Key:      "1234567890",
		},
		Inventory: "testdata/inventory.yml",
		GenEnable: true,
		GenOutput: "stdout",
	}

	var err error
	out := captureStdout(func() { err = run(opts) })
	require.NoError(t, err)
	assert.JSONEq(t, `[{"Name":"dev1","Host":"dev1.umputun.dev","Port":22,"User":"test","Tags":null},
		{"Name":"dev2","Host":"dev2.umputun.dev","Port":22,"User":"test","Tags":null}]`, out)
}

func Test_setupLogMasksLongestSecretFirst(t *testing.T) {
	oldStdout := os.Stdout
	r, w, err := os.Pipe()
	require.NoError(t, err)
	os.Stdout = w
	defer func() {
		os.Stdout = oldStdout
		setupLog(true)
	}()

	secs := []string{"prod-db", "prod-db-Xk29!zz"}
	setupLog(true, secs...)
	log.Printf("[INFO] value is prod-db-Xk29!zz and prod-db")
	require.NoError(t, w.Close())

	out, err := io.ReadAll(r)
	require.NoError(t, err)
	assert.NotContains(t, string(out), "Xk29!zz")
	assert.Contains(t, string(out), "and ****")
	assert.Equal(t, []string{"prod-db", "prod-db-Xk29!zz"}, secs, "input is not reordered")
}

func TestMakeRunnerTempDir(t *testing.T) {
	tests := []struct {
		name       string
		opts       options
		playbook   *config.PlayBook
		wantTmpDir string
	}{
		{
			name: "command line temp dir",
			opts: options{
				SSHTempDir: "/tmp/custom/cmd",
				SSHKey:     "testdata/test_ssh_key", // add test SSH key
			},
			playbook:   &config.PlayBook{},
			wantTmpDir: "/tmp/custom/cmd",
		},
		{
			name: "playbook temp dir",
			opts: options{
				SSHKey: "testdata/test_ssh_key", // add test SSH key
			},
			playbook: &config.PlayBook{
				SSHTempDir: "/tmp/custom/playbook",
			},
			wantTmpDir: "",
		},
		{
			name: "no temp dir",
			opts: options{
				SSHKey: "testdata/test_ssh_key", // add test SSH key
			},
			playbook:   &config.PlayBook{},
			wantTmpDir: "",
		},
		{
			name: "command line overrides playbook",
			opts: options{
				SSHTempDir: "/tmp/custom/cmd",
				SSHKey:     "testdata/test_ssh_key", // add test SSH key
			},
			playbook: &config.PlayBook{
				SSHTempDir: "/tmp/custom/playbook",
			},
			wantTmpDir: "/tmp/custom/cmd",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, err := makeRunner(tt.opts, tt.playbook)
			require.NoError(t, err)
			assert.Equal(t, tt.wantTmpDir, r.SSHTempDir)
		})
	}
}

func TestRunWithCustomTempDir(t *testing.T) {
	hostAndPort, teardown := startTestContainer(t)
	defer teardown()

	opts := options{
		SSHUser:      "test",
		SSHKey:       "testdata/test_ssh_key",
		SSHTempDir:   "/tmp/custom/spot", // updated path
		PlaybookFile: "testdata/conf2.yml",
		TaskNames:    []string{"task1"},
		Targets:      []string{hostAndPort},
		Only:         []string{"some command"},
		Dbg:          true,
	}

	logOut := captureStdout(func() {
		err := run(opts)
		require.NoError(t, err)
	})
	t.Log("out\n", logOut)

	assert.Contains(t, logOut, "/tmp/custom/spot/.spot-")
	assert.Contains(t, logOut, "deleted recursively /tmp/custom/spot/.spot-")
}

func Test_connectFailed(t *testing.T) {
	hostAndPort, teardown := startTestContainer(t)
	defer teardown()

	opts := options{
		SSHUser:      "bad_user",
		SSHKey:       "testdata/test_ssh_key",
		PlaybookFile: "testdata/conf.yml",
		TaskNames:    []string{"task1"},
		Targets:      []string{hostAndPort},
		SecretsProvider: SecretsProvider{
			Provider: "spot",
			Conn:     "testdata/test-secrets.db",
			Key:      "1234567890",
		},
	}
	setupLog(true)
	err := run(opts)
	assert.ErrorContains(t, err, `ssh: unable to authenticate`)
}

// runSSHAgent serves an in-memory agent holding the key at keyPath, after rejected freshly generated
// keys the test server doesn't accept, and points SSH_AUTH_SOCK at it.
func runSSHAgent(t *testing.T, keyPath string, rejected int) (stop func()) {
	t.Helper()

	path := fmt.Sprintf("/tmp/%s.sock", uuid.New())
	sock, err := net.Listen("unix", path)
	require.NoError(t, err)

	a := agent.NewKeyring()

	stopCh := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			c, e := sock.Accept()
			if e != nil {
				return
			}

			wg.Go(func() {
				<-stopCh
				c.Close()
			})

			wg.Go(func() {
				defer c.Close()
				agent.ServeAgent(a, c)
			})
		}
	})

	prevAgent, resetAgent := os.LookupEnv("SSH_AUTH_SOCK")
	os.Setenv("SSH_AUTH_SOCK", sock.Addr().String())

	keyBytes, err := os.ReadFile(keyPath)
	require.NoError(t, err)

	signer, err := ssh.ParseRawPrivateKey(keyBytes)
	require.NoError(t, err)

	for range rejected {
		_, k, e := ed25519.GenerateKey(rand.Reader)
		require.NoError(t, e)
		require.NoError(t, a.Add(agent.AddedKey{PrivateKey: k}))
	}
	err = a.Add(agent.AddedKey{PrivateKey: signer})
	require.NoError(t, err)

	return func() {
		if resetAgent {
			os.Setenv("SSH_AUTH_SOCK", prevAgent)
		} else {
			os.Unsetenv("SSH_AUTH_SOCK")
		}

		sock.Close()
		close(stopCh)
		wg.Wait()
	}
}

func getKeyFingerprint(t *testing.T, keyPath string) string {
	t.Helper()

	keyBytes, err := os.ReadFile(keyPath)
	require.NoError(t, err)

	k, err := ssh.ParsePrivateKey(keyBytes)
	require.NoError(t, err)

	return ssh.FingerprintSHA256(k.PublicKey())
}

func Test_sshAgentForwarding(t *testing.T) {
	stop := runSSHAgent(t, "testdata/test_ssh_key", 0)
	defer stop()

	hostAndPort, teardown := startTestContainer(t)
	defer teardown()

	opts := options{
		SSHUser:         "test",
		SSHKey:          "testdata/test_ssh_key",
		ForwardSSHAgent: true,
		Targets:         []string{hostAndPort},
		Dbg:             true,
	}

	cmd := fmt.Sprintf("ssh-add -l | awk \"{ print \\$2 }\" > f1; echo %q > f2; diff f1 f2",
		getKeyFingerprint(t, "testdata/test_ssh_key"))

	opts.PositionalArgs.AdHocCmd = cmd

	setupLog(true)
	err := run(opts)
	require.NoError(t, err)
}

func Test_sshAgentKeyOfferedFirst(t *testing.T) {
	// the accepted key sits after seven the server rejects; sshd's default MaxAuthTries is 6
	stop := runSSHAgent(t, "testdata/test_ssh_key", 7)
	defer stop()

	hostAndPort, teardown := startTestContainer(t)
	defer teardown()

	setupLog(true)

	t.Run("agent only, accepted key is past MaxAuthTries", func(t *testing.T) {
		opts := options{SSHUser: "test", SSHAgent: true, Targets: []string{hostAndPort}}
		opts.PositionalArgs.AdHocCmd = "true"
		err := run(opts)
		require.ErrorContains(t, err, "Too many authentication failures")
	})

	t.Run("-k with agent, matching agent key offered first", func(t *testing.T) {
		opts := options{SSHUser: "test", SSHAgent: true, SSHKey: "testdata/test_ssh_key", Targets: []string{hostAndPort}}
		opts.PositionalArgs.AdHocCmd = "true"
		err := run(opts)
		require.NoError(t, err)
	})
}

func Test_sshUserAndKey(t *testing.T) {

	osUser, err := user.Current()
	require.NoError(t, err)

	testCases := []struct {
		name         string
		opts         options
		conf         config.PlayBook
		expectedUser string
		expectedKey  string
	}{
		{
			name: "from playbook",
			opts: options{},
			conf: config.PlayBook{
				User:   "default_user",
				SSHKey: "default_key",
				Tasks:  []config.Task{},
			},
			expectedUser: "default_user",
			expectedKey:  "default_key",
		},
		{
			name: "command line overrides all",
			opts: options{
				TaskNames: []string{"test_task"},
				SSHUser:   "cmd_user",
				SSHKey:    "cmd_key",
			},
			conf: config.PlayBook{
				User:   "default_user",
				SSHKey: "default_key",
				Tasks: []config.Task{
					{Name: "test_task", User: "task_user"},
				},
			},
			expectedUser: "cmd_user",
			expectedKey:  "cmd_key",
		},
		{
			name: "no user or key in playbook and no in command line",
			opts: options{
				TaskNames: []string{"test_task"},
			},
			conf: config.PlayBook{
				Tasks: []config.Task{
					{Name: "test_task"},
				},
			},
			expectedUser: osUser.Username,
			expectedKey:  filepath.Join(osUser.HomeDir, ".ssh", "id_rsa"),
		},
		{
			name: "SSHAgent set no key in playbook and command line",
			opts: options{
				TaskNames: []string{"test_task"},
				SSHUser:   "cmd_user",
				SSHAgent:  true,
			},
			conf: config.PlayBook{
				Tasks: []config.Task{
					{Name: "test_task"},
				},
			},
			expectedUser: "cmd_user",
			expectedKey:  "",
		},
		{
			name: "SSHAgent should override playbook SSH key",
			opts: options{
				TaskNames: []string{"test_task"},
				SSHUser:   "cmd_user",
				SSHAgent:  true, // SSH agent is enabled
			},
			conf: config.PlayBook{
				User:   "default_user",
				SSHKey: "/path/to/playbook/key", // playbook has SSH key defined
				Tasks: []config.Task{
					{Name: "test_task"},
				},
			},
			expectedUser: "cmd_user",
			expectedKey:  "", // should be empty when using SSH agent, not playbook's key
		},
		{
			name: "SSHAgent with no playbook key should not set default key",
			opts: options{
				TaskNames: []string{"test_task"},
				SSHUser:   "root",
				SSHAgent:  true, // SSH agent is enabled
			},
			conf: config.PlayBook{
				// no SSHKey defined in playbook - this is the reported issue case
				Tasks: []config.Task{
					{Name: "test_task"},
				},
			},
			expectedUser: "root",
			expectedKey:  "", // should be empty, not /root/.ssh/id_rsa
		},
		{
			name: "tilde expansion in key path",
			opts: options{
				TaskNames: []string{"test_task"},
				SSHUser:   "cmd_user",
				SSHKey:    "~/cmd_key",
			},
			conf: config.PlayBook{
				User:   "default_user",
				SSHKey: "~/default_key",
				Tasks: []config.Task{
					{Name: "test_task", User: "task_user"},
				},
			},
			expectedUser: "cmd_user",
			expectedKey:  fmt.Sprintf("%s/cmd_key", os.Getenv("HOME")),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			key, err := sshKey(tc.opts.SSHAgent, tc.opts.SSHKey, &tc.conf)
			require.NoError(t, err, "sshKey should not return an error")
			assert.Equal(t, tc.expectedKey, key, "key should match expected key")
			sshUser, err := sshUser(tc.opts.SSHUser, &tc.conf)
			require.NoError(t, err, "sshUser should not return an error")
			assert.Equal(t, tc.expectedUser, sshUser, "sshUser should match expected user")
		})
	}
}

func Test_sshUserNilPlaybook(t *testing.T) {
	t.Run("nil playbook, cli user wins", func(t *testing.T) {
		var got string
		var err error
		assert.NotPanics(t, func() { got, err = sshUser("cliuser", nil) })
		require.NoError(t, err)
		assert.Equal(t, "cliuser", got)
	})

	t.Run("nil playbook without cli user falls back to os user", func(t *testing.T) {
		orig := userProvider
		defer func() { userProvider = orig }()
		userProvider = &mockUserInfoProvider{user: &user.User{Username: "osuser"}}
		got, err := sshUser("", nil)
		require.NoError(t, err)
		assert.Equal(t, "osuser", got)
	})
}

type mockUserInfoProvider struct {
	user *user.User
	err  error
}

func (p *mockUserInfoProvider) Current() (*user.User, error) {
	if p.err != nil {
		return nil, p.err
	}
	return p.user, nil
}

func TestAdHocConf(t *testing.T) {

	t.Run("default SSH user, key left to makeRunner", func(t *testing.T) {
		mockUser := &user.User{
			Username: "testuser",
			HomeDir:  "/tmp/test-home",
		}
		userProvider = &mockUserInfoProvider{user: mockUser}
		defer func() { userProvider = &defaultUserInfoProvider{} }()

		// call adHocConf with empty options and mock provider.
		opts := options{}
		pbook := &config.PlayBook{}
		pbook, err := setAdHocSSH(opts, pbook)
		require.NoError(t, err)

		assert.Equal(t, mockUser.Username, pbook.User)
		assert.Empty(t, pbook.SSHKey)
	})

	t.Run("provided SSH user and key", func(t *testing.T) {
		mockUser := &user.User{
			Username: "testuser",
			HomeDir:  "/tmp/test-home",
		}
		userProvider = &mockUserInfoProvider{user: mockUser}
		defer func() { userProvider = &defaultUserInfoProvider{} }()

		opts := options{
			SSHUser: "customuser",
			SSHKey:  "/tmp/custom-key",
		}
		pbook := &config.PlayBook{
			User:   "customuser",
			SSHKey: "/tmp/custom-key",
		}
		pbook, err := setAdHocSSH(opts, pbook)
		require.NoError(t, err)
		assert.Equal(t, opts.SSHUser, pbook.User)
		assert.Equal(t, opts.SSHKey, pbook.SSHKey)
	})

	t.Run("error getting current user", func(t *testing.T) {
		userProvider = &mockUserInfoProvider{err: errors.New("user error")}
		defer func() { userProvider = &defaultUserInfoProvider{} }()
		opts := options{}
		pbook := &config.PlayBook{}
		_, err := setAdHocSSH(opts, pbook)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "can't get current user")
	})

	t.Run("provided user and no key skips user lookup", func(t *testing.T) {
		userProvider = &mockUserInfoProvider{err: errors.New("user error")}
		defer func() { userProvider = &defaultUserInfoProvider{} }()

		opts := options{
			SSHUser: "customuser",
		}
		pbook, err := setAdHocSSH(opts, &config.PlayBook{User: "customuser"})
		require.NoError(t, err)
		assert.Equal(t, "customuser", pbook.User)
		assert.Empty(t, pbook.SSHKey)
	})
}

func TestExpandPath(t *testing.T) {
	testCases := []struct {
		name         string
		input        string
		expectedPath string
		expectedErr  error
	}{
		{"expand absolute path", "/home/testuser/myfile.txt", "/home/testuser/myfile.txt", nil},
		{"expand relative path", "testdata/myfile.txt", "testdata/myfile.txt", nil},
		{"expand tilde path", "~/myfile.txt", filepath.Join(os.Getenv("HOME"), "myfile.txt"), nil},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// replace the tilde with the home directory
			if strings.HasPrefix(tc.input, "~/") {
				tc.input = filepath.Join(os.Getenv("HOME"), tc.input[2:])
			}

			// call expandPath with the modified input
			p, err := expandPath(tc.input)
			require.Equal(t, tc.expectedErr, err)
			assert.Equal(t, tc.expectedPath, p)
		})
	}
}

func Test_formatErrorString(t *testing.T) {
	tbl := []struct {
		name   string
		input  string
		output string
	}{
		{
			name:  "Two errors",
			input: `* can't run task "ad-hoc" for target "dev": 2 error(s) occurred: [0] {error 1}, [1] {error 2}`,
			output: `* can't run task "ad-hoc" for target "dev": 2 error(s) occurred:
   [0] error 1
   [1] error 2
`,
		},
		{
			name:   "Different string without errors",
			input:  `Different string without errors`,
			output: `Different string without errors`,
		},
		{
			name:  "No errors",
			input: `  * can't run task "ad-hoc" for target "dev": 0 error(s) occurred:`,
			output: `* can't run task "ad-hoc" for target "dev": 0 error(s) occurred:
`,
		},
		{
			name:  "One error",
			input: `* can't run task "ad-hoc" for target "dev": 1 error(s) occurred: [0] {error 1}`,
			output: `* can't run task "ad-hoc" for target "dev": 1 error(s) occurred:
   [0] error 1
`,
		},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.output, formatErrorString(tt.input))
		})
	}
}

func Test_targetsForTask(t *testing.T) {
	tests := []struct {
		name           string
		opts           options
		taskName       string
		conf           *config.PlayBook
		expectedResult []string
	}{
		{
			name: "non-default targets specified on command line",
			opts: options{
				Targets: []string{"target1", "target2"},
			},
			taskName:       "task1",
			conf:           &config.PlayBook{},
			expectedResult: []string{"target1", "target2"},
		},
		{
			name: "task with targets defined and default in command line",
			opts: options{
				Targets: []string{"default"},
			},
			taskName: "task1",
			conf: &config.PlayBook{
				Tasks: []config.Task{
					{
						Name:    "task1",
						Targets: []string{"target3", "target4"},
					},
				},
			},
			expectedResult: []string{"target3", "target4"},
		},
		{
			name: "task without targets defined",
			opts: options{
				Targets: []string{"default"},
			},
			taskName: "task2",
			conf: &config.PlayBook{
				Tasks: []config.Task{
					{
						Name:    "task1",
						Targets: []string{"target3", "target4"},
					},
					{
						Name: "task2",
					},
				},
			},
			expectedResult: []string{"default"},
		},
		{
			name: "default target with no task targets",
			opts: options{
				Targets: []string{"default"},
			},
			taskName:       "task3",
			conf:           &config.PlayBook{},
			expectedResult: []string{"default"},
		},
		{
			name: "non-existing task",
			opts: options{
				Targets: []string{"default"},
			},
			taskName: "task3",
			conf: &config.PlayBook{
				Tasks: []config.Task{
					{
						Name:    "task1",
						Targets: []string{"target3", "target4"},
					},
				},
			},
			expectedResult: []string{"default"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := targetsForTask(tc.opts.Targets, tc.taskName, tc.conf)
			assert.Equal(t, tc.expectedResult, result)
		})
	}
}

func TestEnvVars(t *testing.T) {
	os.Setenv("ENV_VAR", "envValue")
	defer os.Unsetenv("ENV_VAR")

	tests := []struct {
		name          string
		cliVars       map[string]string
		envFileData   string
		unreadable    bool
		expectedVars  map[string]string
		expectedError bool
		errContains   string
	}{
		{
			name: "override env file vars",
			cliVars: map[string]string{
				"key1": "cliValue1",
				"key2": "cliValue2",
			},
			envFileData: `vars:
  key1: fileValue1
  key2: fileValue2
  key3: fileValue3
  key4: "${ENV_VAR}"
  key5: "${ENV_VAR_NOT_FOUND}"
  key6: "$ENV_VAR"
`,
			expectedVars: map[string]string{
				"key1": "cliValue1",
				"key2": "cliValue2",
				"key3": "fileValue3",
				"key4": "envValue",
				"key5": "",
				"key6": "envValue",
			},
			expectedError: false,
		},
		{
			name: "no env file vars",
			cliVars: map[string]string{
				"key1": "cliValue1",
				"key2": "cliValue2",
			},
			envFileData: "",
			expectedVars: map[string]string{
				"key1": "cliValue1",
				"key2": "cliValue2",
			},
			expectedError: false,
		},
		{
			name: "system env var replacement",
			cliVars: map[string]string{
				"key1": "$ENV_VAR",
				"key2": "${ENV_VAR}",
				"key3": "${ENV_VAR_NOT_FOUND}",
			},
			envFileData: "",
			expectedVars: map[string]string{
				"key1": "envValue",
				"key2": "envValue",
				"key3": "",
			},
			expectedError: false,
		},
		{
			name:          "unparsable env file",
			cliVars:       map[string]string{"key1": "cliValue1"},
			envFileData:   "vars:\n  key1: [unclosed\n",
			expectedVars:  nil,
			expectedError: true,
			errContains:   "can't parse env file",
		},
		{
			name:          "unreadable env file",
			cliVars:       map[string]string{"key1": "cliValue1"},
			envFileData:   "vars:\n  key1: fileValue1\n",
			unreadable:    true,
			expectedVars:  nil,
			expectedError: true,
			errContains:   "can't open env file",
		},
		{
			name:          "env file with comments only",
			cliVars:       map[string]string{"key1": "cliValue1"},
			envFileData:   "# no vars yet\n",
			expectedVars:  map[string]string{"key1": "cliValue1"},
			expectedError: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			envFile := "/tmp/env-not-exist.yaml"
			if tt.envFileData != "" {
				file, err := os.CreateTemp("", "*.yaml")
				if err != nil {
					t.Fatalf("could not create temp file: %v", err)
				}
				defer os.Remove(file.Name()) // clean up

				if _, err = file.WriteString(tt.envFileData); err != nil {
					t.Fatalf("could not write to temp file: %v", err)
				}

				if err = file.Close(); err != nil {
					t.Fatalf("could not close temp file: %v", err)
				}
				if tt.unreadable {
					require.NoError(t, os.Chmod(file.Name(), 0o000))
				}
				envFile = file.Name()
			}

			actualVars, err := envVars(tt.cliVars, envFile)
			if err != nil && !tt.expectedError {
				t.Errorf("envVars() error = %v, expectedError %v", err, tt.expectedError)
				return
			}
			if err == nil && tt.expectedError {
				t.Errorf("envVars() expected error, got none")
				return
			}
			if tt.errContains != "" {
				require.ErrorContains(t, err, tt.errContains)
				require.ErrorContains(t, err, envFile)
			}

			assert.Equal(t, tt.expectedVars, actualVars)
		})
	}
}

func startTestContainer(t *testing.T) (hostAndPort string, teardown func()) {
	t.Helper()
	ctx := context.Background()
	pubKey, err := os.ReadFile("testdata/test_ssh_key.pub")
	require.NoError(t, err)

	req := testcontainers.ContainerRequest{
		Image:              "lscr.io/linuxserver/openssh-server:latest",
		ExposedPorts:       []string{"2222/tcp"},
		HostConfigModifier: testport.Bind(t, "2222/tcp"),
		WaitingFor:         wait.ForAll(wait.NewLogStrategy("done."), wait.ForMappedPort("2222/tcp")).WithDeadline(time.Second * 60),
		Env: map[string]string{
			"PUBLIC_KEY": string(pubKey),
			"USER_NAME":  "test",
			"TZ":         "Etc/UTC",
		},
	}
	container, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: req,
		Started:          true,
	})
	require.NoError(t, err)

	port, err := container.MappedPort(ctx, "2222")
	require.NoError(t, err)
	host, err := container.Host(ctx)
	require.NoError(t, err)
	return fmt.Sprintf("%s:%s", host, port.Port()), func() { container.Terminate(ctx) }
}

// captureStdout captures everything written to stdout within the function fn
func captureStdout(fn func()) string {
	// keep backup of the real stdout
	old := os.Stdout
	defer func() { os.Stdout = old }()

	r, w, _ := os.Pipe()
	os.Stdout = w

	fn()

	w.Close()

	out, _ := io.ReadAll(r)
	return string(out)
}

func Test_resolveTaskNames(t *testing.T) {
	allTasks := []config.Task{
		{Name: "deploy-app", Tags: []string{"deploy", "prod"}},
		{Name: "deploy-db", Tags: []string{"deploy", "prod"}},
		{Name: "test", Tags: []string{"test"}},
		{Name: "lint"},
	}

	pbMock := &mocks.PlaybookMock{
		AllTasksFunc: func() []config.Task { return allTasks },
		TasksByTagFunc: func(tag string) []string {
			var res []string
			for _, t := range allTasks {
				for _, tt := range t.Tags {
					if strings.EqualFold(tt, tag) {
						res = append(res, t.Name)
						break
					}
				}
			}
			return res
		},
	}

	t.Run("exact name match", func(t *testing.T) {
		result, err := resolveTaskNames([]string{"deploy-app"}, pbMock)
		require.NoError(t, err)
		assert.Equal(t, []string{"deploy-app"}, result)
	})

	t.Run("tag match", func(t *testing.T) {
		result, err := resolveTaskNames([]string{"deploy"}, pbMock)
		require.NoError(t, err)
		assert.Equal(t, []string{"deploy-app", "deploy-db"}, result)
	})

	t.Run("exact name takes priority over tag", func(t *testing.T) {
		result, err := resolveTaskNames([]string{"test"}, pbMock)
		require.NoError(t, err)
		assert.Equal(t, []string{"test"}, result)
	})

	t.Run("mixed name and tag", func(t *testing.T) {
		result, err := resolveTaskNames([]string{"lint", "deploy"}, pbMock)
		require.NoError(t, err)
		assert.Equal(t, []string{"lint", "deploy-app", "deploy-db"}, result)
	})

	t.Run("no match returns error", func(t *testing.T) {
		_, err := resolveTaskNames([]string{"unknown"}, pbMock)
		assert.EqualError(t, err, `task or tag "unknown" not found`)
	})

	t.Run("case insensitive name match", func(t *testing.T) {
		result, err := resolveTaskNames([]string{"Deploy-App"}, pbMock)
		require.NoError(t, err)
		assert.Equal(t, []string{"deploy-app"}, result)
	})

	t.Run("deduplicates name and tag overlap", func(t *testing.T) {
		result, err := resolveTaskNames([]string{"deploy-app", "deploy"}, pbMock)
		require.NoError(t, err)
		assert.Equal(t, []string{"deploy-app", "deploy-db"}, result)
	})

	t.Run("deduplicates overlapping tags", func(t *testing.T) {
		result, err := resolveTaskNames([]string{"deploy", "prod"}, pbMock)
		require.NoError(t, err)
		assert.Equal(t, []string{"deploy-app", "deploy-db"}, result)
	})
}

func Test_makeRunnerWithoutKey(t *testing.T) {
	orig := userProvider
	defer func() { userProvider = orig }()
	userProvider = &mockUserInfoProvider{user: &user.User{Username: "test", HomeDir: t.TempDir()}}

	remoteTask := config.Task{Name: "t1", Commands: []config.Cmd{{Name: "c1", Script: "echo 1"}}}
	localTask := config.Task{Name: "t2", Commands: []config.Cmd{{Name: "c2", Script: "echo 2", Options: config.CmdOptions{Local: true}}}}

	taggedTask := config.Task{Name: "t3", Tags: []string{"build"}, Commands: localTask.Commands}
	remoteTagged := config.Task{Name: "t4", Tags: []string{"deploy"}, Commands: remoteTask.Commands}

	tests := []struct {
		name    string
		local   bool
		gen     bool
		adHoc   string
		taskSel []string
		tasks   []config.Task
		wantErr string
	}{
		{name: "local mode skips key lookup", local: true, tasks: []config.Task{remoteTask}},
		{name: "local-only commands skip key lookup", tasks: []config.Task{localTask}},
		{name: "remote command requires key", tasks: []config.Task{localTask, remoteTask}, wantErr: "private key file"},
		{name: "ad-hoc command requires key", adHoc: "echo 1", wantErr: "private key file"},
		{name: "gen skips key lookup", gen: true, tasks: []config.Task{remoteTask}},
		{name: "selected local task skips key lookup", taskSel: []string{"t2"}, tasks: []config.Task{localTask, remoteTask}},
		{name: "selected remote task requires key", taskSel: []string{"t1"}, tasks: []config.Task{localTask, remoteTask},
			wantErr: "private key file"},
		{name: "one of selected tasks is remote", taskSel: []string{"t2", "t1"}, tasks: []config.Task{localTask, remoteTask},
			wantErr: "private key file"},
		{name: "selected tag of local task skips key lookup", taskSel: []string{"build"}, tasks: []config.Task{taggedTask, remoteTask}},
		{name: "selected tag of remote task requires key", taskSel: []string{"deploy"}, tasks: []config.Task{localTask, remoteTagged},
			wantErr: "private key file"},
		{name: "unknown task is left to the run", taskSel: []string{"nope"}, tasks: []config.Task{localTask, remoteTask}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := options{Local: tt.local, GenEnable: tt.gen, TaskNames: tt.taskSel}
			opts.PositionalArgs.AdHocCmd = tt.adHoc
			_, err := makeRunner(opts, &config.PlayBook{Tasks: tt.tasks})
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
		})
	}
}

func Test_makeRunnerChecksTempDir(t *testing.T) {
	remoteTask := config.Task{Name: "t1", Commands: []config.Cmd{{Name: "c1", Script: "echo 1"}}}
	localTask := config.Task{Name: "t2", Commands: []config.Cmd{{Name: "c2", Script: "echo 2", Options: config.CmdOptions{Local: true}}}}
	tests := []struct {
		name, temp string
		local      bool
		task       config.Task
		wantErr    bool
	}{
		{name: "valid", temp: "/var/tmp/spot-1", task: remoteTask},
		{name: "not set", task: remoteTask},
		{name: "space", temp: "/tmp/Deploy Staging", task: remoteTask, wantErr: true},
		{name: "home", temp: "~/tmp", task: remoteTask, wantErr: true},
		{name: "local mode", temp: `C:\Temp Dir`, local: true, task: remoteTask},
		{name: "local commands only", temp: `C:\Temp Dir`, task: localTask},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := options{SSHTempDir: tt.temp, Local: tt.local, SSHKey: "testdata/test_ssh_key"}
			_, err := makeRunner(opts, &config.PlayBook{Tasks: []config.Task{tt.task}})
			if tt.wantErr {
				require.ErrorContains(t, err, fmt.Sprintf("--temp %q is not an absolute path", tt.temp))
				return
			}
			require.NoError(t, err)
		})
	}
}

func Test_makeRunnerKnownHosts(t *testing.T) {
	home := t.TempDir()
	orig := userProvider
	defer func() { userProvider = orig }()
	userProvider = &mockUserInfoProvider{user: &user.User{Username: "test", HomeDir: home}}
	require.NoError(t, os.WriteFile(filepath.Join(home, "known_hosts"), nil, 0o600))

	tests := []struct {
		name string
		opts options
		err  string
	}{
		{"home dir expanded", options{SSHKey: "testdata/test_ssh_key", KnownHosts: new("~/known_hosts")}, ""},
		{"missing file", options{SSHKey: "testdata/test_ssh_key", KnownHosts: new("~/missing")}, filepath.Join(home, "missing")},
		{"empty value", options{SSHKey: "testdata/test_ssh_key", KnownHosts: new("")}, "no such file or directory"},
		{"empty value in local mode", options{Local: true, KnownHosts: new("")}, ""},
		{"missing file is not loaded in local mode", options{Local: true, KnownHosts: new("~/missing")}, ""},
		{"not set", options{SSHKey: "testdata/test_ssh_key"}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := makeRunner(tc.opts, &config.PlayBook{})
			if tc.err != "" {
				require.ErrorContains(t, err, "can't load known hosts")
				require.ErrorContains(t, err, tc.err)
				return
			}
			require.NoError(t, err)
		})
	}
}

func Test_knownHostsFlag(t *testing.T) {
	tests := []struct {
		name string
		args []string
		env  *string
		want *string
	}{
		{"not set", nil, nil, nil},
		{"flag", []string{"--known-hosts=file1"}, nil, new("file1")},
		{"env", nil, new("file2"), new("file2")},
		{"flag over env", []string{"--known-hosts=file1"}, new("file2"), new("file1")},
		{"empty flag", []string{"--known-hosts="}, nil, new("")},
		{"empty flag as a separate argument", []string{"--known-hosts", ""}, nil, new("")},
		{"empty env", nil, new(""), new("")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SPOT_KNOWN_HOSTS", "")
			require.NoError(t, os.Unsetenv("SPOT_KNOWN_HOSTS"))
			if tc.env != nil {
				t.Setenv("SPOT_KNOWN_HOSTS", *tc.env)
			}
			var opts options
			_, err := flags.ParseArgs(&opts, tc.args)
			require.NoError(t, err)
			assert.Equal(t, tc.want, opts.KnownHosts)
		})
	}
}

func Test_makePlaybookStash(t *testing.T) {
	makeOpts := func(args ...string) options {
		var opts options
		_, err := flags.ParseArgs(&opts, append([]string{"--secrets.provider=stash", "--secrets.stash.url=https://127.0.0.1:1",
			"--secrets.stash.token=tkn", "--playbook=testdata/missing.yml"}, args...))
		require.NoError(t, err)
		return opts
	}
	t.Setenv("SPOT_KNOWN_HOSTS", "")
	require.NoError(t, os.Unsetenv("SPOT_KNOWN_HOSTS"))

	tests := []struct {
		name string
		args []string
		err  string
	}{
		{"refused before the playbook loads", nil, "stash secrets provider requires --known-hosts"},
		{"with known hosts", []string{"--known-hosts=file"}, "can't load playbook"},
		{"local", []string{"--local"}, "can't load playbook"},
		{"http url", []string{"--local", "--secrets.stash.url=http://example.com"}, "stash url has to be a full https url"},
		{"no token", []string{"--local", "--secrets.stash.token="}, "stash token is not set"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := makePlaybook(makeOpts(tc.args...), "")
			require.ErrorContains(t, err, tc.err)
			assert.NotContains(t, err.Error(), "tkn")
		})
	}

	t.Run("env", func(t *testing.T) {
		t.Setenv("SPOT_SECRETS_PROVIDER", "stash")
		t.Setenv("SPOT_SECRETS_STASH_URL", "https://stash.example.com")
		t.Setenv("SPOT_SECRETS_STASH_TOKEN", "tkn")
		var opts options
		_, err := flags.ParseArgs(&opts, nil)
		require.NoError(t, err)
		assert.Equal(t, "stash", opts.SecretsProvider.Provider)
		assert.Equal(t, "https://stash.example.com", opts.SecretsProvider.Stash.URL)
		assert.Equal(t, "tkn", opts.SecretsProvider.Stash.Token)
	})
}
