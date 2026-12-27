package runner

import (
	"bytes"
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/spot/internal/shellquote"
	"github.com/umputun/spot/pkg/config"
	cmocks "github.com/umputun/spot/pkg/config/mocks"
	"github.com/umputun/spot/pkg/executor"
	"github.com/umputun/spot/pkg/runner/mocks"
)

func Test_templaterApply(t *testing.T) {
	tests := []struct {
		name     string
		inp      string
		user     string
		tmpl     templater
		expected string
	}{
		{
			name: "all variables, hostAddr without port",
			inp: "${SPOT_REMOTE_HOST} ${SPOT_REMOTE_USER} ${SPOT_COMMAND} {SPOT_REMOTE_NAME} " +
				"{SPOT_REMOTE_ADDR} {SPOT_REMOTE_PORT}",
			tmpl: templater{
				hostAddr: "example.com",
				hostName: "example",
				command:  "ls",
				task:     &config.Task{Name: "task1", User: "user"},
			},
			expected: "example.com user ls example example.com 22",
		},
		{
			name: "all variables, hostAddr with port",
			inp: "${SPOT_REMOTE_HOST} ${SPOT_REMOTE_USER} ${SPOT_COMMAND} {SPOT_REMOTE_NAME} " +
				"{SPOT_REMOTE_ADDR} {SPOT_REMOTE_PORT}",
			tmpl: templater{
				hostAddr: "example.com:22022",
				hostName: "example",
				command:  "ls",
				task:     &config.Task{Name: "task1", User: "user"},
			},
			expected: "example.com:22022 user ls example example.com 22022",
		},
		{
			name: "all variables, hostAddr ipv6 with port",
			inp: "${SPOT_REMOTE_HOST} ${SPOT_REMOTE_USER} ${SPOT_COMMAND} {SPOT_REMOTE_NAME} " +
				"{SPOT_REMOTE_ADDR} {SPOT_REMOTE_PORT}",
			tmpl: templater{
				hostAddr: "[2001:db8::1]:22022",
				hostName: "example",
				command:  "ls",
				task:     &config.Task{Name: "task1", User: "user"},
			},
			expected: "[2001:db8::1]:22022 user ls example 2001:db8::1 22022",
		},
		{
			name: "no_variables",
			inp:  "no_variables_here",
			tmpl: templater{
				hostAddr: "example.com",
				command:  "ls",
				task:     &config.Task{Name: "task1"},
			},
			expected: "no_variables_here",
		},
		{
			name: "single_dollar_variable",
			inp:  "$SPOT_REMOTE_HOST:$SPOT_REMOTE_USER:$SPOT_COMMAND:$SPOT_REMOTE_NAME",
			tmpl: templater{
				hostAddr: "example.com",
				hostName: "example",
				command:  "ls",
				task:     &config.Task{Name: "task1", User: "user"},
			},
			expected: "example.com:user:ls:example",
		},
		{
			name: "mixed_variables",
			inp:  "{SPOT_REMOTE_HOST}:$SPOT_REMOTE_USER:${SPOT_COMMAND}:{SPOT_TASK}",
			tmpl: templater{
				hostAddr: "example.com",
				command:  "ls",
				task:     &config.Task{Name: "task1", User: "user2"},
			},
			expected: "example.com:user2:ls:task1",
		},
		{
			name: "escaped_variables",
			inp:  "\\${SPOT_REMOTE_HOST}:\\$SPOT_REMOTE_USER:\\${SPOT_COMMAND}",
			tmpl: templater{
				hostAddr: "example.com",
				command:  "ls",
				task:     &config.Task{Name: "task1", User: "user"},
			},
			expected: "\\example.com:\\user:\\ls",
		},
		{
			name: "variables with normal text",
			inp:  "${SPOT_REMOTE_HOST} blah ${SPOT_TASK} ${SPOT_REMOTE_USER}:${SPOT_COMMAND}",
			tmpl: templater{
				hostAddr: "example.com",
				command:  "ls",
				task:     &config.Task{Name: "task1", User: "user2"},
			},
			expected: "example.com blah task1 user2:ls",
		},
		{
			name: "env variables",
			inp:  "${FOO} blah $BAR ${SPOT_REMOTE_USER}:${SPOT_COMMAND}",
			tmpl: templater{
				hostAddr: "example.com",
				command:  "ls",
				task:     &config.Task{Name: "task1", User: "user2"},
				env:      map[string]string{"FOO": "foo_val", "BAR": "bar_val"},
			},
			expected: "foo_val blah bar_val user2:ls",
		},
		{
			name: "single quoted env variable with dollar signs",
			inp:  "Password: ${BCRYPT_PASSWORD}",
			tmpl: templater{
				hostAddr: "example.com",
				command:  "echo",
				task:     &config.Task{Name: "task1", User: "user"},
				env:      map[string]string{"BCRYPT_PASSWORD": sqMarker + "$2a$14$G.j2F3fm9wluTougUU52sOzePOvvpujjRrCoVp5qWVZ6qRJh58ISC"},
			},
			expected: "Password: \\$2a\\$14\\$G.j2F3fm9wluTougUU52sOzePOvvpujjRrCoVp5qWVZ6qRJh58ISC",
		},
		{
			name: "mixed env variables with and without SQ prefix",
			inp:  "${NORMAL} and ${QUOTED}",
			tmpl: templater{
				hostAddr: "example.com",
				command:  "echo",
				task:     &config.Task{Name: "task1", User: "user"},
				env:      map[string]string{"NORMAL": "normal value", "QUOTED": sqMarker + "$special$value"},
			},
			expected: "normal value and \\$special\\$value",
		},
		{
			name: "env variable should not match prefix of longer variable name",
			inp:  `SUBNET_ID="subnet-12345"; echo "subnet=$SUBNET id=$SUBNET_ID"`,
			tmpl: templater{
				hostAddr: "example.com",
				command:  "test",
				task:     &config.Task{Name: "task1", User: "user"},
				env:      map[string]string{"SUBNET": "10.0.0.0/24"},
			},
			expected: `SUBNET_ID="subnet-12345"; echo "subnet=10.0.0.0/24 id=$SUBNET_ID"`,
		},
		{
			name: "env variable with underscore suffix should not be affected by shorter var",
			inp:  "$HOST is different from $HOST_NAME and $HOSTNAME",
			tmpl: templater{
				hostAddr: "example.com",
				command:  "test",
				task:     &config.Task{Name: "task1", User: "user"},
				env:      map[string]string{"HOST": "myhost"},
			},
			expected: "myhost is different from $HOST_NAME and $HOSTNAME",
		},
		{
			name: "env variable at end of string",
			inp:  "value is $SUBNET",
			tmpl: templater{
				hostAddr: "example.com",
				command:  "test",
				task:     &config.Task{Name: "task1", User: "user"},
				env:      map[string]string{"SUBNET": "10.0.0.0/24"},
			},
			expected: "value is 10.0.0.0/24",
		},
		{
			name: "with error msg",
			inp:  "$SPOT_REMOTE_HOST:$SPOT_REMOTE_USER:$SPOT_COMMAND ${SPOT_ERROR} and $SPOT_ERROR",
			tmpl: templater{
				hostAddr: "example.com",
				command:  "ls",
				task:     &config.Task{Name: "task1", User: "user"},
				err:      fmt.Errorf("some error"),
			},
			expected: "example.com:user:ls some error and some error",
		},
		{
			name: "with error msg but no error",
			inp:  "$SPOT_REMOTE_HOST:$SPOT_REMOTE_USER:$SPOT_COMMAND ${SPOT_ERROR}",
			tmpl: templater{
				hostAddr: "example.com",
				command:  "ls",
				task:     &config.Task{Name: "task1", User: "user"},
				err:      nil,
			},
			expected: "example.com:user:ls ",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			actual := tt.tmpl.apply(tt.inp)
			require.Equal(t, tt.expected, actual)
		})
	}
}

func Test_templaterOrder(t *testing.T) {
	tmpl := templater{task: &config.Task{}, captured: map[string]bool{"CAP": true}, env: map[string]string{
		"A": "x$B", "B": "{C}y", "C": "c${D}", "D": "d", "CAP": "v-{D}$A", "E": "$CAP-$D", "Q": sqMarker + "p$D", "R": "\"$Q$A",
		"P": "$P:/opt", "N": "{P}/n", "S": "$P$D", "T": "$U", "U": "$Q$A$S"}}
	const exports = `A="xcdy"; B="cdy"; C="cd"; CAP="v-{D}$A"; D="d"; E="v-{D}$A-d"; P="$P:/opt"; N="${P}/n"; ` +
		`Q="__SQ__:p$D"; R="\"p\$Dxcdy"; S="${P}d"; T="p\$Dxcdy${P}d"; U="p\$Dxcdy${P}d"`
	for range 100 {
		require.Equal(t, exports, strings.Join(tmpl.exports(), "; "))
		require.Equal(t, `xcdy v-{D}$A-d "p\$Dxcdy ${P}/n ${P}d $P`, tmpl.applyScript("$A $E $R $N $S $P"))
		require.Equal(t, `xcdy v-{D}$A-d "p$Dxcdy $P:/opt/n $P:/optd`, tmpl.applyLiteral("$A $E $R $N $S"))
	}

	tmpl.env = map[string]string{"KEY": "FOO", "{KEY}": "bar"}
	for range 100 {
		require.Equal(t, "FOO", tmpl.apply("${KEY}"))
	}

	tmpl.env = map[string]string{"CAP": "prod", "prod_DIR": "bad", "A": "x", "B": "Y", "AY": "bad", "D_Y": "d", "D_Yx": "dx"}
	assert.Equal(t, "prod_DIR prod_DIR", tmpl.apply("${CAP}_DIR {CAP}_DIR"))
	assert.Equal(t, "xY xY xY", tmpl.apply("$A$B $A{B} ${A}${B}"))
	assert.Equal(t, "d dx d d/x dx $D_Yz", tmpl.apply("$D_$B $D_{B}x ${D_{B}} {D_$B}/x {D_{B}$A} $D_{B}z"))

	assert.Equal(t, "dx dY dd", tmpl.apply("$D_{B}$A $D_$B{B} $D_{B}${D_{B}}"))

	tmpl.env = map[string]string{"B": "Y", "D_Y": "d", "D_Y.conf": "dotted", "D_Y-Y": "dashed"}
	assert.Equal(t, "dotted d.log d. dashed d- $D_Yz.conf", tmpl.apply("$D_{B}.conf $D_{B}.log $D_$B. $D_{B}-$B $D_{B}- $D_{B}z.conf"))

	tmpl.env = map[string]string{"N30": "end"}
	for i := range 30 {
		tmpl.env[fmt.Sprintf("N%d", i)] = fmt.Sprintf("${N%d}", i+1)
	}
	assert.Equal(t, "end", tmpl.apply("${N0}"))

	tmpl.env = map[string]string{"P": "$P$S", "S": "tail"}
	assert.Equal(t, "${P}tail", tmpl.apply("$P"))
	assert.Equal(t, "$Ptail", tmpl.applyLiteral("$P"))

	tmpl.env = map[string]string{"A": "x$B", "B": "y{C}", "C": "$C$A", "D": "$A"}
	for range 100 {
		require.Equal(t, "A -> B -> C -> A", tmpl.envLoop())
	}
}

func Test_templaterNames(t *testing.T) {
	tmpl := templater{hostAddr: "h1:2222", task: &config.Task{Name: "t1"}, env: map[string]string{
		"VER": "short", "VER_1": "under", "VER_192.168.1.10": "dotted", "SPOT_TASK": "mine", "A": "{SPOT_TASK}", "Q": sqMarker + "p$VER"}}
	tbl := []struct{ name, inp, want, literal string }{
		{name: "longest name", inp: "$VER $VER_1 ${VER_192.168.1.10} {VER_192.168.1.10}", want: "short under dotted dotted"},
		{name: "unknown longer name", inp: "$VERSION $VER_2 $VER-$VER.", want: "$VERSION $VER_2 short-short."},
		{name: "unknown names and lone signs", inp: "$ { {} ${ ${X} {X} $$VER é$VER", want: "$ { {} ${ ${X} {X} $short éshort"},
		{name: "built-in wins", inp: "$SPOT_TASK $A", want: "t1 t1"},
		{name: "host parts", inp: "$SPOT_REMOTE_ADDR {SPOT_REMOTE_PORT}", want: "h1 2222"},
		{name: "marked value", inp: "a-$Q", want: `a-p\$VER`, literal: "a-p$VER"},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tmpl.apply(tt.inp))
			assert.Equal(t, tt.want, tmpl.applyScript(tt.inp))
			if tt.literal == "" {
				tt.literal = tt.want
			}
			assert.Equal(t, tt.literal, tmpl.applyLiteral(tt.inp))
		})
	}
}

func Test_execCmd(t *testing.T) {
	testingHostAndPort, teardown := startTestContainer(t)
	defer teardown()
	logs := executor.MakeLogs(false, false, nil)
	ctx := context.Background()
	connector, connErr := executor.NewConnector("testdata/test_ssh_key", time.Second*10, logs)
	require.NoError(t, connErr)
	sess, errSess := connector.Connect(ctx, testingHostAndPort, "my-hostAddr", "test")
	require.NoError(t, errSess)

	t.Run("copy a single file", func(t *testing.T) {
		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{
			Copy: config.CopyInternal{Source: "testdata/inventory.yml", Dest: "/tmp/inventory.txt", Direction: "push"}}}
		resp, err := ec.Copy(ctx)
		require.NoError(t, err)
		assert.Equal(t, " {copy: testdata/inventory.yml -> /tmp/inventory.txt}", resp.details)
	})

	t.Run("download a single file", func(t *testing.T) {
		// first upload a file to download
		_, err := sess.Run(ctx, "echo 'test content' > /tmp/download_test.txt", nil)
		require.NoError(t, err)

		tmpFile := "/tmp/spot_test_download_" + fmt.Sprintf("%d", time.Now().UnixNano()) + ".txt"
		defer os.Remove(tmpFile)

		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{
			Copy: config.CopyInternal{Source: "/tmp/download_test.txt", Dest: tmpFile, Direction: "pull"}}}
		resp, err := ec.Copy(ctx)
		require.NoError(t, err)
		assert.Contains(t, resp.details, "direction: pull")

		// verify file was downloaded
		content, err := os.ReadFile(tmpFile)
		require.NoError(t, err)
		assert.Contains(t, string(content), "test content")
	})

	t.Run("download with sudo", func(t *testing.T) {
		// create a file in /srv that needs sudo to read (like other working sudo tests)
		_, err := sess.Run(ctx, "sudo sh -c 'echo sudo-content > /srv/sudo_test.txt && chmod 600 /srv/sudo_test.txt && chown root:root /srv/sudo_test.txt'", nil)
		require.NoError(t, err)
		defer sess.Run(ctx, "sudo rm -f /srv/sudo_test.txt", nil)

		tmpFile := "/tmp/spot_test_sudo_download_" + fmt.Sprintf("%d", time.Now().UnixNano()) + ".txt"
		defer os.Remove(tmpFile)

		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{
			Copy:    config.CopyInternal{Source: "/srv/sudo_test.txt", Dest: tmpFile, Direction: "pull"},
			Options: config.CmdOptions{Sudo: true}}}
		resp, err := ec.Copy(ctx)
		require.NoError(t, err)
		assert.Contains(t, resp.details, "sudo: true")
		assert.Contains(t, resp.details, "direction: pull")

		// verify file was downloaded
		content, err := os.ReadFile(tmpFile)
		require.NoError(t, err)
		assert.Contains(t, string(content), "sudo-content")
	})

	t.Run("download with glob pattern and sudo", func(t *testing.T) {
		// create multiple test files that need sudo
		_, err := sess.Run(ctx, "sudo sh -c 'echo test1 > /srv/test1.log && echo test2 > /srv/test2.log && chmod 600 /srv/*.log && chown root:root /srv/*.log'", nil)
		require.NoError(t, err)
		defer sess.Run(ctx, "sudo rm -f /srv/*.log", nil)

		tmpDir := "/tmp/spot_test_glob_" + fmt.Sprintf("%d", time.Now().UnixNano())
		defer os.RemoveAll(tmpDir)

		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{
			Copy:    config.CopyInternal{Source: "/srv/*.log", Dest: tmpDir, Direction: "pull", Mkdir: true},
			Options: config.CmdOptions{Sudo: true}}}
		resp, err := ec.Copy(ctx)
		require.NoError(t, err)
		assert.Contains(t, resp.details, "sudo: true")
		assert.Contains(t, resp.details, "direction: pull")

		// verify both files were downloaded
		files, err := os.ReadDir(tmpDir)
		require.NoError(t, err)
		assert.Len(t, files, 2, "should have downloaded 2 files")
	})

	t.Run("download relative symlink with sudo", func(t *testing.T) {
		// test downloading relative symlinks (like /etc/os-release -> ../usr/lib/os-release)
		// this reproduces real-world scenario where relative symlinks exist
		_, err := sess.Run(ctx, "sudo sh -c 'mkdir -p /usr/lib && echo real-os-content > /usr/lib/os-release && cd /etc && ln -sf ../usr/lib/os-release os-release && chmod 600 /usr/lib/os-release /etc/os-release && chown root:root /usr/lib/os-release /etc/os-release'", nil)
		require.NoError(t, err)
		defer sess.Run(ctx, "sudo rm -f /etc/os-release /usr/lib/os-release", nil)

		tmpFile := "/tmp/spot_test_relative_symlink_" + fmt.Sprintf("%d", time.Now().UnixNano()) + ".txt"
		defer os.Remove(tmpFile)

		// download should work and get the actual file content, not symlink
		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{
			Copy:    config.CopyInternal{Source: "/etc/os-release", Dest: tmpFile, Direction: "pull"},
			Options: config.CmdOptions{Sudo: true}}}

		resp, err := ec.Copy(ctx)
		require.NoError(t, err)
		assert.Contains(t, resp.details, "sudo: true")
		assert.Contains(t, resp.details, "direction: pull")

		// verify the actual file content was downloaded (not symlink)
		content, err := os.ReadFile(tmpFile)
		require.NoError(t, err)
		assert.Contains(t, string(content), "real-os-content")
	})

	t.Run("download with sudo keeps staged files private", func(t *testing.T) {
		_, err := sess.Run(ctx, "sudo sh -c 'mkdir -p /srv/priv/sub && echo one > /srv/priv/a.key && echo two > /srv/priv/b.key && "+
			"chmod 600 /srv/priv/*.key && chown -R root:root /srv/priv'", nil)
		require.NoError(t, err)
		defer sess.Run(ctx, "sudo rm -rf /srv/priv", nil)

		for _, src := range []string{"/srv/priv/a.key", "/srv/priv/*.key"} {
			t.Run(src, func(t *testing.T) {
				var staged []string
				spy := &mocks.InterfaceMock{
					RunFunc:    sess.Run,
					DeleteFunc: sess.Delete,
					DownloadFunc: func(ctx context.Context, remote, local string, opts *executor.UpDownOpts) error {
						out, e := sess.Run(ctx, fmt.Sprintf("stat -c '%%a %%U' %s", filepath.Dir(remote)), nil)
						require.NoError(t, e)
						staged = append(staged, out...)
						out, e = sess.Run(ctx, fmt.Sprintf("sudo -u nobody sh -c 'cat %[1]s/a.key 2>/dev/null || echo denied'",
							filepath.Dir(remote)), nil)
						require.NoError(t, e)
						staged = append(staged, out...)
						return sess.Download(ctx, remote, local, opts)
					},
				}
				dst := t.TempDir()
				if !strings.Contains(src, "*") {
					dst = filepath.Join(dst, "a.key")
				}
				ec := execCmd{exec: spy, tsk: &config.Task{Name: "test"}, sshTmpDir: "/tmp/custom-pull/dir", cmd: config.Cmd{
					Copy:    config.CopyInternal{Source: src, Dest: dst, Direction: "pull"},
					Options: config.CmdOptions{Sudo: true}}}
				_, err := ec.Copy(ctx)
				require.NoError(t, err)
				assert.Equal(t, []string{"700 test", "denied"}, staged)
				if strings.Contains(src, "*") {
					dst = filepath.Join(dst, "a.key")
				}
				content, err := os.ReadFile(dst)
				require.NoError(t, err)
				assert.Equal(t, "one\n", string(content))
			})
		}
	})

	t.Run("download with sudo through a temp dir with special characters", func(t *testing.T) {
		_, err := sess.Run(ctx, "sudo sh -c 'mkdir -p /srv/pat && echo one > /srv/pat/a.key && echo two > /srv/pat/b.key'", nil)
		require.NoError(t, err)
		defer sess.Run(ctx, "sudo rm -rf /srv/pat", nil)

		tbl := []struct {
			name, src, tmpDir, err string
			want                   []string
		}{
			{name: "brackets", src: "/srv/pat/a.key", tmpDir: "/tmp/backup[prod]", err: `temporary directory "/tmp/backup[prod]"`},
			{name: "brackets, glob", src: "/srv/pat/*.key", tmpDir: "/tmp/backup[prod]", err: `temporary directory "/tmp/backup[prod]"`},
			{name: "backslash", src: "/srv/pat/a.key", tmpDir: `/tmp/back\up`, err: `temporary directory "/tmp/back\\up"`},
			{name: "variable", src: "/srv/pat/a.key", tmpDir: "$HOME/tmp", err: `temporary directory "$HOME/tmp"`},
			{name: "variable, glob", src: "/srv/pat/*.key", tmpDir: "/home/$USER", err: `temporary directory "/home/$USER"`},
			{name: "backtick", src: "/srv/pat/a.key", tmpDir: "/tmp/`id -u`", err: "temporary directory \"/tmp/`id -u`\""},
			{name: "newline", src: "/srv/pat/a.key", tmpDir: "/tmp/a\nb", err: `temporary directory "/tmp/a\nb"`},
			{name: "carriage return", src: "/srv/pat/a.key", tmpDir: "/tmp/a\rb", err: `temporary directory "/tmp/a\rb"`},
			{name: "star and question mark, glob", src: "/srv/pat/*.key", tmpDir: "/tmp/st*r?", want: []string{"a.key", "b.key"}},
		}
		for _, tt := range tbl {
			t.Run(tt.name, func(t *testing.T) {
				dir := t.TempDir()
				ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, sshTmpDir: tt.tmpDir, cmd: config.Cmd{
					Copy:    config.CopyInternal{Source: tt.src, Dest: dir, Direction: "pull"},
					Options: config.CmdOptions{Sudo: true}}}
				_, err := ec.Copy(ctx)
				if tt.err != "" {
					require.ErrorContains(t, err, tt.err)
					return
				}
				require.NoError(t, err)
				entries, err := os.ReadDir(dir)
				require.NoError(t, err)
				var got []string
				for _, e := range entries {
					got = append(got, e.Name())
				}
				assert.Equal(t, tt.want, got)
			})
		}
	})

	t.Run("failed download with sudo leaves nothing staged", func(t *testing.T) {
		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, sshTmpDir: "/tmp/failed-pull", cmd: config.Cmd{
			Copy:    config.CopyInternal{Source: "/srv/no-such-file", Dest: t.TempDir(), Direction: "pull"},
			Options: config.CmdOptions{Sudo: true}}}
		_, err := ec.Copy(ctx)
		require.ErrorContains(t, err, "can't prepare file for download")
		out, err := sess.Run(ctx, "ls -A /tmp/failed-pull", nil)
		require.NoError(t, err)
		assert.Empty(t, out)
	})

	t.Run("copy with invalid direction", func(t *testing.T) {
		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{
			Copy: config.CopyInternal{Source: "testdata/inventory.yml", Dest: "/tmp/inventory.txt", Direction: "invalid"}}}
		_, err := ec.Copy(ctx)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid copy direction")
	})

	t.Run("copy pull relative symlink without sudo", func(t *testing.T) {
		// test regular download (without sudo) handles relative symlinks correctly via SFTP
		// this should work fine since SFTP follows symlinks naturally

		// create a real file and a relative symlink pointing to it
		_, err := sess.Run(ctx, "echo 'symlink-content' > /tmp/real-file.txt", nil)
		require.NoError(t, err)
		_, err = sess.Run(ctx, "cd /tmp && ln -sf real-file.txt symlink-file.txt", nil)
		require.NoError(t, err)
		defer sess.Run(ctx, "rm -f /tmp/real-file.txt /tmp/symlink-file.txt", nil)

		tmpFile := "/tmp/spot_test_symlink_nosudo_" + fmt.Sprintf("%d", time.Now().UnixNano()) + ".txt"
		defer os.Remove(tmpFile)

		// download the symlink without sudo (regular download via SFTP)
		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{
			Copy: config.CopyInternal{Source: "/tmp/symlink-file.txt", Dest: tmpFile, Direction: "pull"}}}

		_, err = ec.Copy(ctx)
		require.NoError(t, err)

		// verify content was downloaded correctly
		content, err := os.ReadFile(tmpFile)
		require.NoError(t, err)
		assert.Contains(t, string(content), "symlink-content")
	})

	t.Run("copy pull with local execution", func(t *testing.T) {
		localExec := executor.NewLocal(logs)
		ec := execCmd{exec: localExec, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{
			Copy:    config.CopyInternal{Source: "/tmp/test.txt", Dest: "./test.txt", Direction: "pull"},
			Options: config.CmdOptions{Local: true}}}
		_, err := ec.Copy(ctx)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "cannot use direction=pull with local execution")
	})

	t.Run("mcopy with mixed directions", func(t *testing.T) {
		// create remote files to download
		_, err := sess.Run(ctx, "echo 'content1' > /tmp/mcopy_test1.txt", nil)
		require.NoError(t, err)
		_, err = sess.Run(ctx, "echo 'content2' > /tmp/mcopy_test2.txt", nil)
		require.NoError(t, err)

		// create local file to upload
		tmpUpload := "/tmp/mcopy_upload_" + strconv.Itoa(rand.Int())
		err = os.WriteFile(tmpUpload, []byte("upload content"), 0o644)
		require.NoError(t, err)
		defer os.Remove(tmpUpload)

		tmpDownload1 := "/tmp/mcopy_download1_" + strconv.Itoa(rand.Int())
		tmpDownload2 := "/tmp/mcopy_download2_" + strconv.Itoa(rand.Int())
		tmpRemoteUpload := "/tmp/mcopy_uploaded_" + strconv.Itoa(rand.Int())
		defer os.Remove(tmpDownload1)
		defer os.Remove(tmpDownload2)

		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{
			MCopy: []config.CopyInternal{
				{Source: "/tmp/mcopy_test1.txt", Dest: tmpDownload1, Direction: "pull"},
				{Source: tmpUpload, Dest: tmpRemoteUpload, Direction: "push"},
				{Source: "/tmp/mcopy_test2.txt", Dest: tmpDownload2, Direction: "pull"},
			}}}
		resp, err := ec.Mcopy(ctx)
		require.NoError(t, err)
		assert.Contains(t, resp.details, "<-") // pull indicator
		assert.Contains(t, resp.details, "->") // push indicator

		// verify downloads worked
		content1, err := os.ReadFile(tmpDownload1)
		require.NoError(t, err)
		assert.Contains(t, string(content1), "content1")

		content2, err := os.ReadFile(tmpDownload2)
		require.NoError(t, err)
		assert.Contains(t, string(content2), "content2")

		// verify upload worked
		out, err := sess.Run(ctx, "cat "+tmpRemoteUpload, nil)
		require.NoError(t, err)
		assert.Contains(t, out[0], "upload content")
	})

	t.Run("wait done", func(t *testing.T) {
		time.AfterFunc(time.Second, func() {
			_, _ = sess.Run(ctx, "touch /tmp/wait.done", nil)
		})
		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Wait: config.WaitInternal{
			Command: "cat /tmp/wait.done", Timeout: 2 * time.Second, CheckDuration: time.Millisecond * 100}}}
		resp, err := ec.Wait(ctx)
		require.NoError(t, err)
		t.Log(resp.details)
	})

	t.Run("wait multiline done", func(t *testing.T) {
		time.AfterFunc(time.Second, func() {
			_, _ = sess.Run(ctx, "touch /tmp/wait.done", nil)
		})
		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Wait: config.WaitInternal{
			Command: "echo this is wait\ncat /tmp/wait.done", Timeout: 2 * time.Second, CheckDuration: time.Millisecond * 100}}}
		resp, err := ec.Wait(ctx)
		require.NoError(t, err)
		t.Log(resp.details)
	})

	t.Run("copy glob with sudo", func(t *testing.T) {
		defer sess.Run(ctx, "sudo rm -rf /srv/sg-1 /srv/sg-2 /srv/sg-3 /srv/sg-4 /srv/sg-5 /srv/sg-6 /srv/sg-7 /srv/sg-8 *.sg9 /*.sg10 spot-pwned", nil)
		tbl := []struct {
			name, pattern, dst, prep, listDir, wantErr string
			files, want                                []string
		}{
			{name: "single star match with shell characters into existing dir", pattern: "*.txt", dst: "/srv/sg-1",
				prep: "sudo mkdir -p /srv/sg-1", listDir: "/srv/sg-1", files: []string{"it's a b;$(touch spot-pwned).txt"},
				want: []string{"it's a b;$(touch spot-pwned).txt"}},
			{name: "single star match with command substitution into existing dir", pattern: "*.txt", dst: "/srv/sg-5",
				prep: "sudo mkdir -p /srv/sg-5", listDir: "/srv/sg-5", files: []string{"a b;$(touch spot-pwned).txt"},
				want: []string{"a b;$(touch spot-pwned).txt"}},
			{name: "single question match into existing dir", pattern: "app?.yml", dst: "/srv/sg-2", prep: "sudo mkdir -p /srv/sg-2",
				listDir: "/srv/sg-2", files: []string{"app1.yml"}, want: []string{"app1.yml"}},
			{name: "multiple question matches into existing dir", pattern: "app?.yml", dst: "/srv/sg-3", prep: "sudo mkdir -p /srv/sg-3",
				listDir: "/srv/sg-3", files: []string{"app1.yml", "app2.yml"}, want: []string{"app1.yml", "app2.yml"}},
			{name: "single bracket match as new name", pattern: "app[12].yml", dst: "/srv/sg-4/new.yml", prep: "sudo mkdir -p /srv/sg-4",
				listDir: "/srv/sg-4", files: []string{"app1.yml"}, want: []string{"new.yml"}},
			{name: "multiple star matches with a dotfile into new dir", pattern: "*env", dst: "/srv/sg-6/new", prep: "sudo mkdir -p /srv/sg-6",
				listDir: "/srv/sg-6/new", files: []string{".env", "xenv"}, want: []string{".env", "xenv"}},
			{name: "multiple question matches with a dotfile into new dir", pattern: "?env", dst: "/srv/sg-7/new", prep: "sudo mkdir -p /srv/sg-7",
				listDir: "/srv/sg-7/new", files: []string{".env", "xenv"}, want: []string{".env", "xenv"}},
			{name: "multiple matches into the home directory as ./", pattern: "*.sg9", dst: "./",
				listDir: "a.sg9 b.sg9", files: []string{"a.sg9", "b.sg9"}, want: []string{"a.sg9", "b.sg9"}},
			{name: "multiple matches into the root directory", pattern: "*.sg10", dst: "/",
				listDir: "/a.sg10 /b.sg10", files: []string{"a.sg10", "b.sg10"}, want: []string{"/a.sg10", "/b.sg10"}},
			{name: "multiple matches with a failed move", pattern: "*.yml", dst: "/srv/sg-8", prep: "sudo mkdir -p /srv/sg-8/a.yml/keep",
				files: []string{"a.yml", "b.yml"}, wantErr: "can't move file"},
		}
		for _, tt := range tbl {
			t.Run(tt.name, func(t *testing.T) {
				dir := t.TempDir()
				for _, f := range tt.files {
					require.NoError(t, os.WriteFile(filepath.Join(dir, f), []byte("content of "+f), 0o600))
				}
				_, err := sess.Run(ctx, cmp.Or(tt.prep, "true"), nil)
				require.NoError(t, err)

				ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{
					Copy:    config.CopyInternal{Source: filepath.Join(dir, tt.pattern), Dest: tt.dst, Direction: "push"},
					Options: config.CmdOptions{Sudo: true}}}
				_, err = ec.Copy(ctx)
				if tt.wantErr != "" {
					require.ErrorContains(t, err, tt.wantErr)
					return
				}
				require.NoError(t, err)

				out, err := sess.Run(ctx, "sudo ls -1A "+tt.listDir, nil)
				require.NoError(t, err)
				assert.ElementsMatch(t, tt.want, out)
			})
		}
		out, err := sess.Run(ctx, "ls -1dA /.spot-* 2>/dev/null || true", nil)
		require.NoError(t, err)
		assert.Empty(t, out, "no staging directory in the root")
		_, err = sess.Run(ctx, "test ! -e spot-pwned", nil)
		assert.NoError(t, err, "a matched file name must not run as a command")
	})

	t.Run("copy with sudo and a space in dst", func(t *testing.T) {
		defer sess.Run(ctx, "sudo rm -rf /srv/sp /srv/b", nil)
		dir := t.TempDir()
		for _, f := range []string{"a.txt", "b.txt"} {
			require.NoError(t, os.WriteFile(filepath.Join(dir, f), []byte(f), 0o600))
		}
		tbl := []struct {
			name, src, dst string
			refused        bool
		}{
			{name: "single file", src: "a.txt", dst: "/srv/sp/a b/one", refused: true},
			{name: "several files", src: "*.txt", dst: "/srv/sp/a b", refused: true},
			{name: "space with a variable", src: "a.txt", dst: "$HOME/a b", refused: true},
			{name: "space after a braced variable", src: "*.txt", dst: "${HOME}/a b/", refused: true},
			{name: "space in a default value", src: "*.txt", dst: "${NOPE:-/srv/sp/a b}", refused: true},
			{name: "space after an escaped one", src: "*.txt", dst: `/srv/sp/a\ b/c d/`, refused: true},
			{name: "space after a quoted part", src: "*.txt", dst: `"/srv/sp"/a b/`, refused: true},
			{name: "escaped, single file", src: "a.txt", dst: `/srv/sp/a\ b/one`},
			{name: "escaped, several files", src: "*.txt", dst: `/srv/sp/c\ d`},
			{name: "quoted", src: "a.txt", dst: `"/srv/sp/a b/two"`},
			{name: "spaces around", src: "a.txt", dst: " /srv/sp/three "},
			{name: "space in a quoted default value", src: "a.txt", dst: `${NOPE:-"/srv/sp/a b/three"}`},
			{name: "space inside a substitution", src: "a.txt", dst: "/srv/sp/$(echo four)${NOPE:-a}"},
			{name: "nested substitution", src: "a.txt", dst: "/srv/sp/$(basename $(echo x/five.d) .d)"},
			{name: "escaped apostrophe", src: "a.txt", dst: `'/srv/sp/a b/o'\''s six'`},
		}
		_, err := sess.Run(ctx, `sudo mkdir -p "/srv/sp/a b"`, nil)
		require.NoError(t, err)
		for _, tt := range tbl {
			t.Run(tt.name, func(t *testing.T) {
				ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Options: config.CmdOptions{Sudo: true},
					Copy: config.CopyInternal{Source: filepath.Join(dir, tt.src), Dest: tt.dst, Direction: "push"}}}
				_, err := ec.Copy(ctx)
				if tt.refused {
					require.ErrorContains(t, err, "escape the space")
					return
				}
				require.NoError(t, err)
			})
		}
		out, err := sess.Run(ctx, "sudo find /srv/sp /srv/b -type f 2>/dev/null | sort", nil)
		require.NoError(t, err)
		assert.Equal(t, []string{"/srv/sp/a b/o's six", "/srv/sp/a b/one", "/srv/sp/a b/three", "/srv/sp/a b/two", "/srv/sp/c d/a.txt", "/srv/sp/c d/b.txt", "/srv/sp/five", "/srv/sp/foura", "/srv/sp/three"}, out)
	})

	t.Run("wait done with sudo", func(t *testing.T) {
		time.AfterFunc(time.Second, func() {
			_, _ = sess.Run(ctx, "sudo touch /srv/wait.done", nil)
		})
		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Wait: config.WaitInternal{
			Command: "cat /srv/wait.done", Timeout: 2 * time.Second, CheckDuration: time.Millisecond * 100},
			Options: config.CmdOptions{Sudo: true}}}
		resp, err := ec.Wait(ctx)
		require.NoError(t, err)
		t.Log(resp.details)
	})

	t.Run("wait failed", func(t *testing.T) {
		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Wait: config.WaitInternal{
			Command: "cat /tmp/wait.never-done", Timeout: 1 * time.Second, CheckDuration: time.Millisecond * 100}}}
		_, err := ec.Wait(ctx)
		require.EqualError(t, err, "timeout exceeded")
	})

	t.Run("wait multiline failed", func(t *testing.T) {
		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Wait: config.WaitInternal{
			Command: "echo this is wait\ncat /tmp/wait.never-done", Timeout: 1 * time.Second, CheckDuration: time.Millisecond * 100}}}
		_, err := ec.Wait(ctx)
		require.EqualError(t, err, "timeout exceeded")
	})

	t.Run("wait failed with sudo", func(t *testing.T) {
		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Wait: config.WaitInternal{
			Command: "cat /srv/wait.never-done", Timeout: 1 * time.Second, CheckDuration: time.Millisecond * 100},
			Options: config.CmdOptions{Sudo: true}}}
		_, err := ec.Wait(ctx)
		require.EqualError(t, err, "timeout exceeded")
	})

	t.Run("wait with secret ending in $name", func(t *testing.T) {
		for _, sudo := range []bool{false, true} {
			_, err := sess.Run(ctx, "sudo rm -f /tmp/wait.secret", nil)
			require.NoError(t, err)
			ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Wait: config.WaitInternal{
				Command: `printf %s "$PASS" > /tmp/wait.secret`, Timeout: time.Second, CheckDuration: time.Millisecond * 100},
				Secrets: map[string]string{"PASS": "p@ss$word"},
				Options: config.CmdOptions{Sudo: sudo, Secrets: []string{"PASS"}}}}
			_, err = ec.Wait(ctx)
			require.NoError(t, err, "sudo: %v", sudo)
			out, err := sess.Run(ctx, "cat /tmp/wait.secret", nil)
			require.NoError(t, err)
			assert.Equal(t, []string{"p@ss$word"}, out, "sudo: %v", sudo)
		}
	})

	t.Run("sudo condition with secret ending in $name", func(t *testing.T) {
		_, err := sess.Run(ctx, "sudo rm -f /tmp/cond.secret", nil)
		require.NoError(t, err)
		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Condition: `printf %s "$PASS" > /tmp/cond.secret`,
			Script: "echo condition true", Name: "test", Secrets: map[string]string{"PASS": "p@ss$word"},
			Options: config.CmdOptions{Sudo: true, Secrets: []string{"PASS"}}}}
		resp, err := ec.Script(ctx)
		require.NoError(t, err)
		assert.Contains(t, resp.details, "echo condition true")
		out, err := sess.Run(ctx, "cat /tmp/cond.secret", nil)
		require.NoError(t, err)
		assert.Equal(t, []string{"p@ss$word"}, out)

		ec.cmd.Condition = "! " + ec.cmd.Condition
		resp, err = ec.Script(ctx)
		require.NoError(t, err)
		assert.Equal(t, " {skip: test}", resp.details)
	})

	t.Run("sudo script with secret ending in $name and a non-default ssh shell", func(t *testing.T) {
		_, err := sess.Run(ctx, "sudo rm -f /tmp/script.secret", nil)
		require.NoError(t, err)
		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Script: `printf %s "$PASS" > /tmp/script.secret`,
			Name: "test", SSHShell: "sh", Secrets: map[string]string{"PASS": "p@ss$word"},
			Options: config.CmdOptions{Sudo: true, Secrets: []string{"PASS"}}}}
		_, err = ec.Script(ctx)
		require.NoError(t, err)
		out, err := sess.Run(ctx, "cat /tmp/script.secret", nil)
		require.NoError(t, err)
		assert.Equal(t, []string{"p@ss$word"}, out)
	})

	t.Run("delete a single file", func(t *testing.T) {
		_, err := sess.Run(ctx, "touch /tmp/delete.me", nil)
		require.NoError(t, err)
		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Delete: config.DeleteInternal{
			Location: "/tmp/delete.me"}}}
		_, err = ec.Delete(ctx)
		require.NoError(t, err)
	})

	t.Run("delete a multi-files", func(t *testing.T) {
		_, err := sess.Run(ctx, "touch /tmp/delete1.me /tmp/delete2.me ", nil)
		require.NoError(t, err)
		_, err = sess.Run(ctx, "ls /tmp/delete1.me", nil)
		require.NoError(t, err)
		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{MDelete: []config.DeleteInternal{
			{Location: "/tmp/delete1.me"}, {Location: "/tmp/delete2.me"}}}}
		_, err = ec.MDelete(ctx)
		require.NoError(t, err)
		_, err = sess.Run(ctx, "ls /tmp/delete1.me", nil)
		require.Error(t, err)
		_, err = sess.Run(ctx, "ls /tmp/delete2.me", nil)
		require.Error(t, err)
	})

	t.Run("delete files recursive", func(t *testing.T) {
		var err error
		_, err = sess.Run(ctx, "mkdir -p /tmp/delete-recursive", nil)
		require.NoError(t, err)
		_, err = sess.Run(ctx, "touch /tmp/delete-recursive/delete1.me", nil)
		require.NoError(t, err)
		_, err = sess.Run(ctx, "touch /tmp/delete-recursive/delete2.me", nil)
		require.NoError(t, err)

		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Delete: config.DeleteInternal{
			Location: "/tmp/delete-recursive", Recursive: true}}}

		_, err = ec.Delete(ctx)
		require.NoError(t, err)

		_, err = sess.Run(ctx, "ls /tmp/delete-recursive", nil)
		require.Error(t, err, "should not exist")
	})

	t.Run("delete files recursive with exclude", func(t *testing.T) {
		var err error
		_, err = sess.Run(ctx, "mkdir -p /tmp/delete-exclude/keep", nil)
		require.NoError(t, err)
		_, err = sess.Run(ctx, "touch /tmp/delete-exclude/delete1.me /tmp/delete-exclude/keep/keep.me", nil)
		require.NoError(t, err)

		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Delete: config.DeleteInternal{
			Location: "/tmp/delete-exclude", Recursive: true, Exclude: []string{"keep/keep.me"}}}}

		_, err = ec.Delete(ctx)
		require.NoError(t, err)

		_, err = sess.Run(ctx, "ls /tmp/delete-exclude/delete1.me", nil)
		require.Error(t, err, "should be deleted")
		_, err = sess.Run(ctx, "ls /tmp/delete-exclude/keep/keep.me", nil)
		require.NoError(t, err, "excluded file should survive")
	})

	t.Run("delete with exclude and sudo rejected", func(t *testing.T) {
		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Delete: config.DeleteInternal{
			Location: "/srv/delete-exclude", Recursive: true, Exclude: []string{"keep.me"}},
			Options: config.CmdOptions{Sudo: true}}}
		_, err := ec.Delete(ctx)
		require.ErrorContains(t, err, "not supported with sudo")
		require.ErrorContains(t, err, "/srv/delete-exclude", "error should name the offending location")
	})

	t.Run("delete with exclude without recur rejected", func(t *testing.T) {
		_, err := sess.Run(ctx, "mkdir -p /tmp/delete-norecur", nil)
		require.NoError(t, err)
		_, err = sess.Run(ctx, "touch /tmp/delete-norecur/keep.me", nil)
		require.NoError(t, err)
		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Delete: config.DeleteInternal{
			Location: "/tmp/delete-norecur", Exclude: []string{"keep.me"}}}}
		_, err = ec.Delete(ctx)
		require.ErrorContains(t, err, "requires recursive")
		require.ErrorContains(t, err, "/tmp/delete-norecur", "error should name the offending location")
		_, err = sess.Run(ctx, "ls /tmp/delete-norecur/keep.me", nil)
		require.NoError(t, err, "nothing should be deleted when validation fails")
	})

	t.Run("delete files recursive with non-matching nested exclude", func(t *testing.T) {
		var err error
		_, err = sess.Run(ctx, "mkdir -p /tmp/delete-exclude2/logs/archive", nil)
		require.NoError(t, err)
		_, err = sess.Run(ctx, "touch /tmp/delete-exclude2/logs/archive/drop.log", nil)
		require.NoError(t, err)

		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Delete: config.DeleteInternal{
			Location: "/tmp/delete-exclude2", Recursive: true, Exclude: []string{"logs/archive/keep.log"}}}}

		_, err = ec.Delete(ctx)
		require.NoError(t, err)

		_, err = sess.Run(ctx, "ls /tmp/delete-exclude2", nil)
		require.Error(t, err, "directory should be fully removed when exclusion matches nothing")
	})

	t.Run("mdelete with exclude and sudo rejected before deleting", func(t *testing.T) {
		_, err := sess.Run(ctx, "touch /tmp/mdelete-first.me", nil)
		require.NoError(t, err)
		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{MDelete: []config.DeleteInternal{
			{Location: "/tmp/mdelete-first.me"}, {Location: "/tmp/whatever", Recursive: true, Exclude: []string{"keep.me"}}},
			Options: config.CmdOptions{Sudo: true}}}
		_, err = ec.MDelete(ctx)
		require.ErrorContains(t, err, "not supported with sudo")
		require.ErrorContains(t, err, "/tmp/whatever", "error should name the offending location")
		_, err = sess.Run(ctx, "ls /tmp/mdelete-first.me", nil)
		require.NoError(t, err, "first location should not be deleted")
	})

	t.Run("delete file with sudo", func(t *testing.T) {
		_, err := sess.Run(ctx, "sudo touch /srv/delete.me", nil)
		require.NoError(t, err)
		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Delete: config.DeleteInternal{
			Location: "/srv/delete.me"}, Options: config.CmdOptions{Sudo: false}}}

		_, err = ec.Delete(ctx)
		require.Error(t, err, "should fail because of missing sudo")

		ec = execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Delete: config.DeleteInternal{
			Location: "/srv/delete.me"}, Options: config.CmdOptions{Sudo: true}}}

		_, err = ec.Delete(ctx)
		require.NoError(t, err, "should fail pass with sudo")
	})

	t.Run("delete files recursive with sudo", func(t *testing.T) {
		var err error
		_, err = sess.Run(ctx, "sudo mkdir -p /srv/delete-recursive", nil)
		require.NoError(t, err)
		_, err = sess.Run(ctx, "sudo touch /srv/delete-recursive/delete1.me", nil)
		require.NoError(t, err)
		_, err = sess.Run(ctx, "sudo touch /srv/delete-recursive/delete2.me", nil)
		require.NoError(t, err)

		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Delete: config.DeleteInternal{
			Location: "/srv/delete-recursive", Recursive: true}, Options: config.CmdOptions{Sudo: true}}}

		_, err = ec.Delete(ctx)
		require.NoError(t, err)

		_, err = sess.Run(ctx, "ls /srv/delete-recursive", nil)
		require.Error(t, err, "should not exist")
	})

	t.Run("condition false", func(t *testing.T) {
		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Condition: "ls /srv/test.condition",
			Script: "echo 'condition false'", Name: "test"}}
		resp, err := ec.Script(ctx)
		require.NoError(t, err)
		assert.Equal(t, " {skip: test}", resp.details)
	})

	t.Run("condition true", func(t *testing.T) {
		_, err := sess.Run(ctx, "sudo touch /srv/test.condition", nil)
		require.NoError(t, err)
		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Condition: "ls -la /srv/test.condition",
			Script: "echo condition true", Name: "test"}}
		resp, err := ec.Script(ctx)
		require.NoError(t, err)
		assert.Equal(t, " {script: /bin/sh -c 'echo condition true'}", resp.details)
	})

	t.Run("single-line command reaches the shell unchanged", func(t *testing.T) {
		for _, tt := range singleLineCases {
			for _, sudo := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, sudo %v", tt.name, sudo), func(t *testing.T) {
					ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Name: "test", Environment: tt.env,
						Script: tt.script + " > /tmp/single-line.out", Secrets: tt.secrets,
						Options: config.CmdOptions{Sudo: sudo, Secrets: slices.Collect(maps.Keys(tt.secrets))}}}
					_, err := ec.Script(ctx)
					require.NoError(t, err)
					out, err := sess.Run(ctx, "cat /tmp/single-line.out; sudo rm -f /tmp/single-line.out", nil)
					require.NoError(t, err)
					assert.Equal(t, []string{tt.want}, out)
				})
			}
		}
	})

	t.Run("wait and condition with quotes", func(t *testing.T) {
		for _, sudo := range []bool{false, true} {
			check := `test "$(echo x y | awk '{print $2}')" = y && test 'a  b' = "a  b"`
			ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Name: "test", Condition: check,
				Script: "echo ran", Options: config.CmdOptions{Sudo: sudo}}}
			resp, err := ec.Script(ctx)
			require.NoError(t, err)
			assert.NotContains(t, resp.details, "skip")

			ec.cmd = config.Cmd{Name: "test", Options: config.CmdOptions{Sudo: sudo},
				Wait: config.WaitInternal{Command: check, Timeout: time.Second, CheckDuration: 50 * time.Millisecond}}
			_, err = ec.Wait(ctx)
			require.NoError(t, err)
		}
	})

	t.Run("echo with sudo keeps an apostrophe", func(t *testing.T) {
		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Name: "test", Echo: "it's a  b",
			Options: config.CmdOptions{Sudo: true}}}
		resp, err := ec.Echo(ctx)
		require.NoError(t, err)
		assert.Equal(t, " {echo: it's a  b}", resp.details)
	})

	t.Run("condition true, sudo only", func(t *testing.T) {
		// check without sudo condition on root-only file
		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Condition: "cat /etc/shadow",
			Script: "echo condition true", Name: "test"}}
		resp, err := ec.Script(ctx)
		require.NoError(t, err)
		assert.Equal(t, " {skip: test}", resp.details)

		// check with sudo condition on root-only file
		ec = execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Condition: "cat /etc/shadow",
			Script: "echo condition true", Name: "test", Options: config.CmdOptions{Sudo: true}}}
		resp, err = ec.Script(ctx)
		require.NoError(t, err)
		assert.Equal(t, " {script: /bin/sh -c 'echo condition true', sudo: true}", resp.details)
	})

	t.Run("multiline condition, sudo only", func(t *testing.T) {
		for _, tt := range []struct {
			sudo bool
			want string
		}{
			{sudo: false, want: " {skip: test}"},
			{sudo: true, want: " {script: /bin/sh -c 'echo condition true', sudo: true}"},
		} {
			ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Condition: "true\ntest -r /etc/shadow",
				Script: "echo condition true", Name: "test", Options: config.CmdOptions{Sudo: tt.sudo}}}
			resp, err := ec.Script(ctx)
			require.NoError(t, err)
			assert.Equal(t, tt.want, resp.details)
		}
	})

	t.Run("condition true inverted", func(t *testing.T) {
		_, err := sess.Run(ctx, "sudo touch /srv/test.condition", nil)
		require.NoError(t, err)
		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Condition: "! ls -la /srv/test.condition",
			Script: "echo condition true", Name: "test"}}
		resp, err := ec.Script(ctx)
		require.NoError(t, err)
		assert.Equal(t, " {skip: test}", resp.details)
	})

	t.Run("sync command", func(t *testing.T) {
		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Sync: config.SyncInternal{
			Source: "testdata", Dest: "/tmp/sync.testdata", Exclude: []string{"conf2.yml"}}, Name: "test"}}
		resp, err := ec.Sync(ctx)
		require.NoError(t, err)
		assert.Equal(t, " {sync: testdata -> /tmp/sync.testdata}", resp.details)

		ec = execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Echo: "$(ls -la /tmp/sync.testdata)", Name: "test"}}
		resp, err = ec.Echo(ctx)
		require.NoError(t, err)
		assert.Contains(t, resp.details, "conf.yml")
		assert.NotContains(t, resp.details, "conf2.yml")
	})

	t.Run("msync command", func(t *testing.T) {
		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{MSync: []config.SyncInternal{
			{Source: "testdata", Dest: "/tmp/sync.testdata_m1", Exclude: []string{"conf2.yml"}},
			{Source: "testdata", Dest: "/tmp/sync.testdata_m2"},
		}, Name: "test"}}
		resp, err := ec.Msync(ctx)
		require.NoError(t, err)
		assert.Equal(t, " {sync: testdata -> /tmp/sync.testdata_m1, testdata -> /tmp/sync.testdata_m2}", resp.details)

		ec = execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Echo: "$(ls -la /tmp/sync.testdata_m1)",
			Name: "test"}}
		resp, err = ec.Echo(ctx)
		require.NoError(t, err)
		assert.Contains(t, resp.details, "conf.yml")
		assert.NotContains(t, resp.details, "conf2.yml")

		ec = execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Echo: "$(ls -la /tmp/sync.testdata_m2)",
			Name: "test"}}
		resp, err = ec.Echo(ctx)
		require.NoError(t, err)
		assert.Contains(t, resp.details, "conf.yml")
		assert.Contains(t, resp.details, "conf2.yml")
	})

	t.Run("dbl-copy non-forced", func(t *testing.T) {
		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{
			Copy: config.CopyInternal{Source: "testdata/inventory.yml", Dest: "/tmp/inventory.txt"}}}
		resp, err := ec.Copy(ctx)
		require.NoError(t, err)
		assert.Equal(t, " {copy: testdata/inventory.yml -> /tmp/inventory.txt}", resp.details)

		wr := bytes.NewBuffer(nil)
		log.SetOutput(io.MultiWriter(wr, os.Stdout))
		// copy again, should be skipped
		resp, err = ec.Copy(ctx)
		require.NoError(t, err)
		assert.Contains(t, wr.String(), "remote file /tmp/inventory.txt identical to local file testdata/inventory.yml, skipping upload")
		assert.Equal(t, " {copy: testdata/inventory.yml -> /tmp/inventory.txt}", resp.details)
	})

	t.Run("dbl-copy forced", func(t *testing.T) {
		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{
			Copy: config.CopyInternal{Source: "testdata/inventory.yml", Dest: "/tmp/inventory.txt", Force: true}}}
		resp, err := ec.Copy(ctx)
		require.NoError(t, err)
		assert.Equal(t, " {copy: testdata/inventory.yml -> /tmp/inventory.txt}", resp.details)

		wr := bytes.NewBuffer(nil)
		log.SetOutput(io.MultiWriter(wr, os.Stdout))
		// copy again, should not be skipped
		resp, err = ec.Copy(ctx)
		require.NoError(t, err)
		assert.NotContains(t, wr.String(), "remote file /tmp/inventory.txt identical to local file testdata/inventory.yml, skipping upload")
		assert.Equal(t, " {copy: testdata/inventory.yml -> /tmp/inventory.txt}", resp.details)
	})

	t.Run("script temp files cleanup", func(t *testing.T) {
		wr := bytes.NewBuffer(nil)
		log.SetOutput(io.MultiWriter(wr, os.Stdout))

		// run a multi-line script that will create temp files
		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{
			Script: "echo 'line1'\necho 'line2'\necho 'line3'",
		}}
		resp, err := ec.Script(ctx)
		require.NoError(t, err)
		t.Logf("resp: %+v", resp)

		// check that the temp file was cleaned up
		_, err = sess.Run(ctx, "ls -la /tmp/spot*", nil)
		require.Error(t, err, "temp script file should be cleaned up")
		_, err = sess.Run(ctx, "ls -la /tmp/.spot-*", nil)
		require.Error(t, err, "temp dir should be cleaned up")

		// also test cleanup on failure
		ec = execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{
			Script: "echo 'line1'\nexit 1\necho 'line3'",
		}}
		_, err = ec.Script(ctx)
		require.Error(t, err)

		// check cleanup after failure
		_, err = sess.Run(ctx, "ls -la /tmp/spot*", nil)
		require.Error(t, err, "temp script file should be cleaned up even after failure")
		_, err = sess.Run(ctx, "ls -la /tmp/.spot-*", nil)
		require.Error(t, err, "temp dir should be cleaned up even after failure")
	})
}

func Test_execEcho(t *testing.T) {
	testingHostAndPort, teardown := startTestContainer(t)
	defer teardown()
	logs := executor.MakeLogs(false, false, nil)
	ctx := context.Background()
	connector, connErr := executor.NewConnector("testdata/test_ssh_key", time.Second*10, logs)
	require.NoError(t, connErr)
	sess, errSess := connector.Connect(ctx, testingHostAndPort, "my-hostAddr", "test")
	require.NoError(t, errSess)

	t.Run("echo command", func(t *testing.T) {
		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Echo: "welcome back", Name: "test"}}
		resp, err := ec.Echo(ctx)
		require.NoError(t, err)
		assert.Equal(t, " {echo: welcome back}", resp.details)

		ec = execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Echo: "echo welcome back", Name: "test"}}
		resp, err = ec.Echo(ctx)
		require.NoError(t, err)
		assert.Equal(t, " {echo: welcome back}", resp.details)

		ec = execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Echo: "$var1 welcome back", Name: "test", Environment: map[string]string{"var1": "foo"}}}
		resp, err = ec.Echo(ctx)
		require.NoError(t, err)
		assert.Equal(t, " {echo: foo welcome back}", resp.details)
	})

	t.Run("echo command with blank line in output", func(t *testing.T) {
		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Echo: "$(echo first; echo; echo second)", Name: "test"}}
		resp, err := ec.Echo(ctx)
		require.NoError(t, err)
		assert.Equal(t, " {echo: first; second}", resp.details)
	})

	t.Run("echo command with whitespace-only line in output", func(t *testing.T) {
		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Echo: "$(echo first; echo '   '; echo second)", Name: "test"}}
		resp, err := ec.Echo(ctx)
		require.NoError(t, err)
		assert.Equal(t, " {echo: first;    ; second}", resp.details)
	})

	t.Run("echo command with condition true", func(t *testing.T) {
		defer os.Remove("/tmp/test.condition")
		_, err := sess.Run(ctx, "touch /tmp/test.condition", nil)
		require.NoError(t, err)
		ec := execCmd{
			exec: sess,
			tsk:  &config.Task{Name: "test"},
			cmd: config.Cmd{
				Echo:      "welcome back",
				Name:      "test",
				Condition: "test -f /tmp/test.condition",
			},
		}
		resp, err := ec.Echo(ctx)
		require.NoError(t, err)
		assert.Equal(t, " {echo: welcome back}", resp.details)
	})

	t.Run("echo command with condition false", func(t *testing.T) {
		ec := execCmd{
			exec: sess,
			tsk:  &config.Task{Name: "test"},
			cmd: config.Cmd{
				Echo:      "welcome back",
				Name:      "test",
				Condition: "test -f /tmp/nonexistent.condition",
			},
		}
		resp, err := ec.Echo(ctx)
		require.NoError(t, err)
		assert.Equal(t, " {skip: test}", resp.details)
	})

	t.Run("echo command with condition true inverted", func(t *testing.T) {
		ec := execCmd{
			exec: sess,
			tsk:  &config.Task{Name: "test"},
			cmd: config.Cmd{
				Echo:      "welcome back",
				Name:      "test",
				Condition: "! test -f /tmp/nonexistent.condition",
			},
		}
		resp, err := ec.Echo(ctx)
		require.NoError(t, err)
		assert.Equal(t, " {echo: welcome back}", resp.details)
	})

	t.Run("echo command with condition false inverted", func(t *testing.T) {
		defer os.Remove("/tmp/test2.condition")
		_, err := sess.Run(ctx, "touch /tmp/test2.condition", nil)
		require.NoError(t, err)
		ec := execCmd{
			exec: sess,
			tsk:  &config.Task{Name: "test"},
			cmd: config.Cmd{
				Echo:      "welcome back",
				Name:      "test",
				Condition: "! test -f /tmp/test2.condition",
			},
		}
		resp, err := ec.Echo(ctx)
		require.NoError(t, err)
		assert.Equal(t, " {skip: test}", resp.details)
	})

	t.Run("echo command with sudo", func(t *testing.T) {
		ec := execCmd{
			exec: sess,
			tsk:  &config.Task{Name: "test"},
			cmd: config.Cmd{
				Echo: "hello from sudo",
				Name: "test",
				Options: config.CmdOptions{
					Sudo: true,
				},
			},
		}
		resp, err := ec.Echo(ctx)
		require.NoError(t, err)
		assert.Equal(t, " {echo: hello from sudo}", resp.details)

		ec = execCmd{
			exec: sess,
			tsk:  &config.Task{Name: "test"},
			cmd: config.Cmd{
				Echo: "$(id)",
				Name: "test",
			},
		}
		resp, err = ec.Echo(ctx)
		require.NoError(t, err)
		assert.Contains(t, resp.details, "uid=911(test)")

		ec.cmd.Options.Sudo = true
		resp, err = ec.Echo(ctx)
		require.NoError(t, err)
		assert.Contains(t, resp.details, "uid=0(root)")
	})
}

func Test_execLine(t *testing.T) {
	testingHostAndPort, teardown := startTestContainer(t)
	defer teardown()
	logs := executor.MakeLogs(false, false, nil)
	ctx := context.Background()
	connector, connErr := executor.NewConnector("testdata/test_ssh_key", time.Second*10, logs)
	require.NoError(t, connErr)
	sess, errSess := connector.Connect(ctx, testingHostAndPort, "my-hostAddr", "test")
	require.NoError(t, errSess)

	t.Run("line command delete", func(t *testing.T) {
		// create a test file with multiple lines
		testFile := "/tmp/test_line_delete.txt"
		_, err := sess.Run(ctx, fmt.Sprintf("echo -e 'line1\\nline2\\nline3' > %s", testFile), nil)
		require.NoError(t, err)
		defer sess.Run(ctx, fmt.Sprintf("rm -f %s", testFile), nil)

		ec := execCmd{
			exec: sess,
			tsk:  &config.Task{Name: "test"},
			cmd: config.Cmd{
				Line: config.LineInternal{
					File:   testFile,
					Match:  "line2",
					Delete: true,
				},
				Name: "test line delete",
			},
		}
		resp, err := ec.Line(ctx)
		require.NoError(t, err)
		assert.Equal(t, " {line: /tmp/test_line_delete.txt, delete: line2}", resp.details)

		// verify line was deleted
		out, err := sess.Run(ctx, fmt.Sprintf("cat %s", testFile), nil)
		require.NoError(t, err)
		assert.Equal(t, []string{"line1", "line3"}, out)
	})

	t.Run("line command replace", func(t *testing.T) {
		// create a test file
		testFile := "/tmp/test_line_replace.txt"
		_, err := sess.Run(ctx, fmt.Sprintf("echo -e 'line1\\nline2\\nline3' > %s", testFile), nil)
		require.NoError(t, err)
		defer sess.Run(ctx, fmt.Sprintf("rm -f %s", testFile), nil)

		ec := execCmd{
			exec: sess,
			tsk:  &config.Task{Name: "test"},
			cmd: config.Cmd{
				Line: config.LineInternal{
					File:    testFile,
					Match:   "line2",
					Replace: "replaced line",
				},
				Name: "test line replace",
			},
		}
		resp, err := ec.Line(ctx)
		require.NoError(t, err)
		assert.Equal(t, " {line: /tmp/test_line_replace.txt, replace: line2}", resp.details)

		// verify line was replaced
		out, err := sess.Run(ctx, fmt.Sprintf("cat %s", testFile), nil)
		require.NoError(t, err)
		assert.Equal(t, []string{"line1", "replaced line", "line3"}, out)
	})

	t.Run("line command replace and append write the text literally", func(t *testing.T) {
		testFile := "/tmp/test_line_literal.txt"
		_, err := sess.Run(ctx, fmt.Sprintf("echo -e 'url=old\\nname=x' > %s", testFile), nil)
		require.NoError(t, err)
		defer sess.Run(ctx, fmt.Sprintf("rm -f %s", testFile), nil)

		replace := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Name: "replace",
			Line: config.LineInternal{File: testFile, Match: "^url=", Replace: `url=db?ssl=1&t=5|x it's \1`}}}
		_, err = replace.Line(ctx)
		require.NoError(t, err)
		add := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Name: "append",
			Line: config.LineInternal{File: testFile, Match: "^alias ll=", Append: "alias ll='ls -l'"}}}
		_, err = add.Line(ctx)
		require.NoError(t, err)

		out, err := sess.Run(ctx, fmt.Sprintf("cat %s", testFile), nil)
		require.NoError(t, err)
		assert.Equal(t, []string{`url=db?ssl=1&t=5|x it's \1`, "name=x", "alias ll='ls -l'"}, out)
	})

	t.Run("line command replace and append keep $ of a single-quoted script value", func(t *testing.T) {
		testFile := "/tmp/test_line_sq_value.txt"
		_, err := sess.Run(ctx, fmt.Sprintf("echo -e 'admin:old\\nkeep' > %s", testFile), nil)
		require.NoError(t, err)
		defer sess.Run(ctx, fmt.Sprintf("rm -f %s", testFile), nil)

		// a script's export HASH='$2a$14$abc' reaches the command env with the single-quote marker
		env := map[string]string{"HASH": sqMarker + "$2a$14$abc"}
		replace := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Name: "replace", Environment: env,
			Line: config.LineInternal{File: testFile, Match: "^admin:", Replace: "admin:$HASH"}}}
		_, err = replace.Line(ctx)
		require.NoError(t, err)
		add := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Name: "append", Environment: env,
			Line: config.LineInternal{File: testFile, Match: "^root:", Append: "root:$HASH"}}}
		_, err = add.Line(ctx)
		require.NoError(t, err)

		out, err := sess.Run(ctx, fmt.Sprintf("cat %s", testFile), nil)
		require.NoError(t, err)
		assert.Equal(t, []string{"admin:$2a$14$abc", "keep", "root:$2a$14$abc"}, out)
	})

	t.Run("line command delete and replace with a single quote in match", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			line config.LineInternal
			want []string
		}{
			{name: "delete", line: config.LineInternal{Match: "alias ll='ls -l'", Delete: true}, want: []string{"keep"}},
			{name: "replace", line: config.LineInternal{Match: "alias ll='ls -l'", Replace: "alias ll='ls -la'"},
				want: []string{"alias ll='ls -la'", "keep"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				testFile := "/tmp/test_line_quote_match.txt"
				_, err := sess.Run(ctx, fmt.Sprintf(`printf '%%s\n' "alias ll='ls -l'" keep > %s`, testFile), nil)
				require.NoError(t, err)
				defer sess.Run(ctx, fmt.Sprintf("rm -f %s", testFile), nil)

				tc.line.File = testFile
				ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Name: tc.name, Line: tc.line}}
				_, err = ec.Line(ctx)
				require.NoError(t, err)

				out, err := sess.Run(ctx, fmt.Sprintf("cat %s", testFile), nil)
				require.NoError(t, err)
				assert.Equal(t, tc.want, out)
			})
		}
	})

	t.Run("line command append with a quoted match adds the line once", func(t *testing.T) {
		testFile := "/tmp/test_line_append_once.txt"
		_, err := sess.Run(ctx, fmt.Sprintf("echo 'first' > %s", testFile), nil)
		require.NoError(t, err)
		defer sess.Run(ctx, fmt.Sprintf("rm -f %s", testFile), nil)

		for range 3 {
			add := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Name: "append",
				Line: config.LineInternal{File: testFile, Match: "alias ll='ls -l'", Append: "alias ll='ls -l'"}}}
			_, err = add.Line(ctx)
			require.NoError(t, err)
		}

		out, err := sess.Run(ctx, fmt.Sprintf("cat %s", testFile), nil)
		require.NoError(t, err)
		assert.Equal(t, []string{"first", "alias ll='ls -l'"}, out)
	})

	t.Run("line command append with a match starting with a dash adds the line once", func(t *testing.T) {
		testFile := "/tmp/test_line_append_dash.txt"
		_, err := sess.Run(ctx, fmt.Sprintf("printf -- '-Xms256m\\n-Xmx512m\\n' > %s", testFile), nil)
		require.NoError(t, err)
		defer sess.Run(ctx, fmt.Sprintf("rm -f %s", testFile), nil)

		for range 2 {
			add := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Name: "append",
				Line: config.LineInternal{File: testFile, Match: "-Xmx", Append: "-Xmx512m"}}}
			_, err = add.Line(ctx)
			require.NoError(t, err)
		}

		out, err := sess.Run(ctx, fmt.Sprintf("cat %s", testFile), nil)
		require.NoError(t, err)
		assert.Equal(t, []string{"-Xms256m", "-Xmx512m"}, out)
	})

	t.Run("line command append to a file without a final newline", func(t *testing.T) {
		testFile := "/tmp/test_line_append_noeol.txt"
		_, err := sess.Run(ctx, fmt.Sprintf("printf 'port=1\\nname=a' > %s", testFile), nil)
		require.NoError(t, err)
		defer sess.Run(ctx, fmt.Sprintf("rm -f %s", testFile), nil)

		add := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Name: "append",
			Line: config.LineInternal{File: testFile, Match: "^debug=", Append: "debug=true"}}}
		_, err = add.Line(ctx)
		require.NoError(t, err)

		out, err := sess.Run(ctx, fmt.Sprintf("cat %s", testFile), nil)
		require.NoError(t, err)
		assert.Equal(t, []string{"port=1", "name=a", "debug=true"}, out)
	})

	t.Run("line command append to a file ending with a carriage return", func(t *testing.T) {
		testFile := "/tmp/test_line_append_cr.txt"
		_, err := sess.Run(ctx, fmt.Sprintf("printf 'port=1\\r\\nname=a\\r' > %s", testFile), nil)
		require.NoError(t, err)
		defer sess.Run(ctx, fmt.Sprintf("rm -f %s", testFile), nil)

		add := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Name: "append",
			Line: config.LineInternal{File: testFile, Match: "^debug=", Append: "debug=true"}}}
		_, err = add.Line(ctx)
		require.NoError(t, err)

		out, err := sess.Run(ctx, fmt.Sprintf("od -An -tx1 %s | tr -d ' \\n'", testFile), nil)
		require.NoError(t, err)
		assert.Equal(t, []string{hex.EncodeToString([]byte("port=1\r\nname=a\r\ndebug=true\n"))}, out)
	})

	t.Run("line command append writes options and backslashes literally", func(t *testing.T) {
		testFile := "/tmp/test_line_append_literal.txt"
		_, err := sess.Run(ctx, fmt.Sprintf("echo 'first' > %s", testFile), nil)
		require.NoError(t, err)
		defer sess.Run(ctx, fmt.Sprintf("rm -f %s", testFile), nil)

		for _, text := range []string{"-n", `PS1='\u@\h\n\$ '`} {
			add := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Name: "append",
				Line: config.LineInternal{File: testFile, Match: "^nomatch$", Append: text}}}
			_, err = add.Line(ctx)
			require.NoError(t, err)
		}

		out, err := sess.Run(ctx, fmt.Sprintf("cat %s", testFile), nil)
		require.NoError(t, err)
		assert.Equal(t, []string{"first", "-n", `PS1='\u@\h\n\$ '`}, out)
	})

	t.Run("line command replace with anchored match", func(t *testing.T) {
		testFile := "/tmp/test_line_anchored.txt"
		_, err := sess.Run(ctx, fmt.Sprintf("echo -e 'port=3000\\nhost=old\\nhostname=keep\\ndb_host=keep' > %s", testFile), nil)
		require.NoError(t, err)
		defer sess.Run(ctx, fmt.Sprintf("rm -f %s", testFile), nil)

		ec := execCmd{
			exec: sess,
			tsk:  &config.Task{Name: "test"},
			cmd: config.Cmd{
				Line: config.LineInternal{File: testFile, Match: "^host=", Replace: "host=new-value"},
				Name: "test line replace anchored",
			},
		}
		resp, err := ec.Line(ctx)
		require.NoError(t, err)
		assert.Equal(t, " {line: /tmp/test_line_anchored.txt, replace: ^host=}", resp.details)

		out, err := sess.Run(ctx, fmt.Sprintf("cat %s", testFile), nil)
		require.NoError(t, err)
		assert.Equal(t, []string{"port=3000", "host=new-value", "hostname=keep", "db_host=keep"}, out)
	})

	t.Run("line command replace with escaped trailing dollar", func(t *testing.T) {
		testFile := "/tmp/test_line_escaped_dollar.txt"
		_, err := sess.Run(ctx, fmt.Sprintf("echo -e 'price=$10\\nname=keep' > %s", testFile), nil)
		require.NoError(t, err)
		defer sess.Run(ctx, fmt.Sprintf("rm -f %s", testFile), nil)

		ec := execCmd{
			exec: sess,
			tsk:  &config.Task{Name: "test"},
			cmd: config.Cmd{
				Line: config.LineInternal{File: testFile, Match: `price=.*\$`, Replace: "price=20"},
				Name: "test line replace escaped dollar",
			},
		}
		_, err = ec.Line(ctx)
		require.NoError(t, err)

		out, err := sess.Run(ctx, fmt.Sprintf("cat %s", testFile), nil)
		require.NoError(t, err)
		assert.Equal(t, []string{"price=20", "name=keep"}, out)
	})

	t.Run("line command replace with end anchor", func(t *testing.T) {
		tbl := []struct {
			name, match string
			want        []string
		}{
			{name: "start and end anchors", match: "^host=old$", want: []string{"host=new", "host=older", "db_host=old"}},
			{name: "end anchor only", match: "host=old$", want: []string{"host=new", "host=older", "host=new"}},
		}
		for _, tt := range tbl {
			t.Run(tt.name, func(t *testing.T) {
				testFile := "/tmp/test_line_end_anchor.txt"
				_, err := sess.Run(ctx, fmt.Sprintf("echo -e 'host=old\\nhost=older\\ndb_host=old' > %s", testFile), nil)
				require.NoError(t, err)
				defer sess.Run(ctx, fmt.Sprintf("rm -f %s", testFile), nil)

				ec := execCmd{
					exec: sess,
					tsk:  &config.Task{Name: "test"},
					cmd: config.Cmd{
						Line: config.LineInternal{File: testFile, Match: tt.match, Replace: "host=new"},
						Name: "test line replace end anchor",
					},
				}
				_, err = ec.Line(ctx)
				require.NoError(t, err)

				out, err := sess.Run(ctx, fmt.Sprintf("cat %s", testFile), nil)
				require.NoError(t, err)
				assert.Equal(t, tt.want, out)
			})
		}
	})

	t.Run("line command append", func(t *testing.T) {
		// create a test file without the pattern
		testFile := "/tmp/test_line_append.txt"
		_, err := sess.Run(ctx, fmt.Sprintf("echo -e 'line1\\nline2' > %s", testFile), nil)
		require.NoError(t, err)
		defer sess.Run(ctx, fmt.Sprintf("rm -f %s", testFile), nil)

		ec := execCmd{
			exec: sess,
			tsk:  &config.Task{Name: "test"},
			cmd: config.Cmd{
				Line: config.LineInternal{
					File:   testFile,
					Match:  "line3",
					Append: "line3",
				},
				Name: "test line append",
			},
		}
		resp, err := ec.Line(ctx)
		require.NoError(t, err)
		assert.Equal(t, " {line: /tmp/test_line_append.txt, append: line3}", resp.details)

		// verify line was appended
		out, err := sess.Run(ctx, fmt.Sprintf("cat %s", testFile), nil)
		require.NoError(t, err)
		assert.Equal(t, []string{"line1", "line2", "line3"}, out)
	})

	t.Run("line command append skip if exists", func(t *testing.T) {
		// create a test file with the pattern already present
		testFile := "/tmp/test_line_append_skip.txt"
		_, err := sess.Run(ctx, fmt.Sprintf("echo -e 'line1\\nline2\\nline3' > %s", testFile), nil)
		require.NoError(t, err)
		defer sess.Run(ctx, fmt.Sprintf("rm -f %s", testFile), nil)

		ec := execCmd{
			exec: sess,
			tsk:  &config.Task{Name: "test"},
			cmd: config.Cmd{
				Line: config.LineInternal{
					File:   testFile,
					Match:  "line2",
					Append: "should not be added",
				},
				Name: "test line append skip",
			},
		}
		resp, err := ec.Line(ctx)
		require.NoError(t, err)
		assert.Equal(t, " {line: /tmp/test_line_append_skip.txt, match: line2, skip: pattern found}", resp.details)

		// verify file unchanged
		out, err := sess.Run(ctx, fmt.Sprintf("cat %s", testFile), nil)
		require.NoError(t, err)
		assert.Equal(t, []string{"line1", "line2", "line3"}, out)
	})

	t.Run("line command with condition", func(t *testing.T) {
		testFile := "/tmp/test_line_condition.txt"
		_, err := sess.Run(ctx, fmt.Sprintf("echo 'test' > %s", testFile), nil)
		require.NoError(t, err)
		defer sess.Run(ctx, fmt.Sprintf("rm -f %s", testFile), nil)

		ec := execCmd{
			exec: sess,
			tsk:  &config.Task{Name: "test"},
			cmd: config.Cmd{
				Line: config.LineInternal{
					File:   testFile,
					Match:  "test",
					Delete: true,
				},
				Name:      "test line with condition",
				Condition: "test -f /tmp/nonexistent.condition",
			},
		}
		resp, err := ec.Line(ctx)
		require.NoError(t, err)
		assert.Equal(t, " {skip: test line with condition}", resp.details)

		// verify file unchanged
		out, err := sess.Run(ctx, fmt.Sprintf("cat %s", testFile), nil)
		require.NoError(t, err)
		assert.Equal(t, []string{"test"}, out)
	})

	t.Run("line command with sudo", func(t *testing.T) {
		// create a test file in a protected directory
		testDir := "/srv/test_line_sudo"
		testFile := "/srv/test_line_sudo/test.txt"
		_, err := sess.Run(ctx, fmt.Sprintf("sudo mkdir -p %s && echo -e 'line1\\nline2\\nline3' | sudo tee %s > /dev/null", testDir, testFile), nil)
		require.NoError(t, err)
		defer sess.Run(ctx, fmt.Sprintf("sudo rm -rf %s", testDir), nil)

		ec := execCmd{
			exec: sess,
			tsk:  &config.Task{Name: "test"},
			cmd: config.Cmd{
				Line: config.LineInternal{
					File:   testFile,
					Match:  "line2",
					Delete: true,
				},
				Name: "test line delete with sudo",
				Options: config.CmdOptions{
					Sudo: true,
				},
			},
		}
		resp, err := ec.Line(ctx)
		require.NoError(t, err)
		assert.Equal(t, " {line: /srv/test_line_sudo/test.txt, delete: line2}", resp.details)

		// verify line was deleted
		out, err := sess.Run(ctx, fmt.Sprintf("sudo cat %s", testFile), nil)
		require.NoError(t, err)
		assert.Equal(t, []string{"line1", "line3"}, out)
	})

	t.Run("line command append with sudo", func(t *testing.T) {
		// create a test file in a protected directory that requires sudo to write
		testDir := "/srv/test_line_append_sudo"
		testFile := "/srv/test_line_append_sudo/authorized_keys"
		_, err := sess.Run(ctx, fmt.Sprintf("sudo mkdir -p %s && echo 'existing-key' | sudo tee %s > /dev/null && sudo chmod 600 %s && sudo chown root:root %s", testDir, testFile, testFile, testFile), nil)
		require.NoError(t, err)
		defer sess.Run(ctx, fmt.Sprintf("sudo rm -rf %s", testDir), nil)

		ec := execCmd{
			exec: sess,
			tsk:  &config.Task{Name: "test"},
			cmd: config.Cmd{
				Line: config.LineInternal{
					File:   testFile,
					Match:  "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5",
					Append: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5 testkey@example.com",
				},
				Name: "test line append with sudo",
				Options: config.CmdOptions{
					Sudo: true,
				},
			},
		}
		resp, err := ec.Line(ctx)
		require.NoError(t, err)
		assert.Equal(t, " {line: /srv/test_line_append_sudo/authorized_keys, append: ssh-ed25519 AAAAC3NzaC1lZDI1NTE5}", resp.details)

		// verify line was appended
		out, err := sess.Run(ctx, fmt.Sprintf("sudo cat %s", testFile), nil)
		require.NoError(t, err)
		assert.Equal(t, []string{"existing-key", "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5 testkey@example.com"}, out)
	})

	t.Run("line command append with sudo to a root-only file without a final newline", func(t *testing.T) {
		testDir := "/srv/test_line_append_sudo_noeol"
		testFile := "/srv/test_line_append_sudo_noeol/authorized_keys"
		_, err := sess.Run(ctx, fmt.Sprintf("sudo mkdir -p %s && printf 'existing-key' | sudo tee %s > /dev/null && sudo chmod 600 %s && sudo chown root:root %s",
			testDir, testFile, testFile, testFile), nil)
		require.NoError(t, err)
		defer sess.Run(ctx, fmt.Sprintf("sudo rm -rf %s", testDir), nil)

		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Name: "append", Options: config.CmdOptions{Sudo: true},
			Line: config.LineInternal{File: testFile, Match: "^ssh-ed25519 ", Append: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5 testkey@example.com"}}}
		_, err = ec.Line(ctx)
		require.NoError(t, err)

		out, err := sess.Run(ctx, fmt.Sprintf("sudo cat %s", testFile), nil)
		require.NoError(t, err)
		assert.Equal(t, []string{"existing-key", "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5 testkey@example.com"}, out)
	})

	t.Run("line command append with sudo and a password", func(t *testing.T) {
		const password = `pa'ss\`
		testFile := "/srv/test_line_append_password"
		_, err := sess.Run(ctx, fmt.Sprintf("printf 'first' | sudo tee %s > /dev/null && sudo chmod 600 %s", testFile, testFile), nil)
		require.NoError(t, err)
		_, err = sess.Run(ctx, fmt.Sprintf("printf '%%s\\n' 'test:%s' | sudo chpasswd && sudo sed -i 's/NOPASSWD: //' /etc/sudoers",
			shellquote.Single(password)), nil)
		require.NoError(t, err)
		_, err = sess.Run(ctx, "sudo -n true", nil)
		require.Error(t, err, "sudo should ask for a password")

		options := config.CmdOptions{Sudo: true, SudoPassword: "PW", Secrets: []string{"PW"}}
		secrets := map[string]string{"PW": password}
		lines := []string{`it's "quoted" $HOME \n`, "-n"}
		for _, line := range lines {
			ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Name: "append", Options: options, Secrets: secrets,
				Line: config.LineInternal{File: testFile, Match: "^nomatch$", Append: line}}}
			_, err = ec.Line(ctx)
			require.NoError(t, err)
		}

		ec := execCmd{exec: sess, cmd: config.Cmd{Options: options, Secrets: secrets}}
		out, err := sess.Run(ctx, ec.wrapWithSudo("cat "+testFile), nil)
		require.NoError(t, err)
		assert.Equal(t, append([]string{"first"}, lines...), out)
	})
}

var singleLineCases = []struct {
	name, script, want string
	env, secrets       map[string]string
}{
	{name: "spaces in single quotes", script: `echo 'a  b'`, want: "a  b"},
	{name: "apostrophe in double quotes", script: `echo "it's"`, want: "it's"},
	{name: "variable in single quotes", script: `echo '$HOME'`, want: "$HOME"},
	{name: "awk program", script: `echo x y | awk '{print $2}'`, want: "y"},
	{name: "backslashes", script: `printf '%s\n' 'a\b'`, want: `a\b`},
	{name: "hash in single quotes", script: `echo 'a # b'`, want: "a # b"},
	{name: "quoted first and last", script: `'echo' 'x'`, want: "x"},
	{name: "env with an apostrophe", script: `echo "$V"`, env: map[string]string{"V": "o'k"}, want: "o'k"},
	{name: "env with a comment and an export", script: `echo "$V"`, env: map[string]string{"V": "a # export b"}, want: "a # export b"},
	{name: "env value kept literal", script: `echo "$V"`, env: map[string]string{"V": sqMarker + "a'$b"}, want: "a'$b"},
	{name: "secret with quotes", script: `printenv S`, secrets: map[string]string{"S": `pa's$word"q`}, want: `pa's$word"q`},
	{name: "secret with a backtick and a backslash", script: `printenv S`, secrets: map[string]string{"S": "Xk9$Lm2#q\"x`id`\\"},
		want: "Xk9$Lm2#q\"x`id`\\"},
	{name: "secret with template text", script: `printenv S`, env: map[string]string{"V": "v"},
		secrets: map[string]string{"S": "$SPOT_TASK {SPOT_REMOTE_HOST} ${V} $V"}, want: "$SPOT_TASK {SPOT_REMOTE_HOST} ${V} $V"},
}

func Test_execCmd_SingleLineLocal(t *testing.T) {
	for _, shell := range []string{"sh", "bash", "dash", "zsh", "fish"} {
		t.Run(shell, func(t *testing.T) {
			path, err := exec.LookPath(shell)
			if err != nil {
				t.Skipf("%s is not installed", shell)
			}
			t.Setenv("SHELL", path)
			for _, tt := range singleLineCases {
				for _, local := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s, local %v", tt.name, local), func(t *testing.T) {
						outFile := filepath.Join(t.TempDir(), "out")
						ec := execCmd{exec: executor.NewLocal(executor.MakeLogs(false, false, nil)), tsk: &config.Task{Name: "test"},
							cmd: config.Cmd{Name: "test", Script: tt.script + " > " + outFile, Environment: tt.env, Secrets: tt.secrets,
								Options: config.CmdOptions{Local: local, Secrets: slices.Collect(maps.Keys(tt.secrets))}}}
						_, err := ec.Script(t.Context())
						require.NoError(t, err)
						out, err := os.ReadFile(outFile)
						require.NoError(t, err)
						assert.Equal(t, tt.want+"\n", string(out))
					})
				}
			}
		})
	}
}

func Test_execCmd_checkFish(t *testing.T) {
	self := map[string]string{"P": "$P:/opt"}
	tbl := []struct {
		name, shell string
		cmd         config.Cmd
		fails       bool
	}{
		{name: "braces", shell: "/usr/bin/fish", cmd: config.Cmd{Script: "echo ${P}", Environment: self}, fails: true},
		{name: "template braces", shell: "fish", cmd: config.Cmd{Script: "echo {P}", Environment: self}, fails: true},
		{name: "braces in its own value", shell: "fish", cmd: config.Cmd{Script: "echo", Environment: map[string]string{"P": "{P}:/opt"}}, fails: true},
		{name: "braces in another value", shell: "fish", fails: true,
			cmd: config.Cmd{Script: "echo", Environment: map[string]string{"P": "$P:/opt", "A": "${P}/a"}}},
		{name: "script file", shell: "fish", cmd: config.Cmd{Script: "true\necho ${P}", Environment: self}, fails: true},
		{name: "inverted cond", shell: "fish", cmd: config.Cmd{Script: "true", Condition: "! test ${P} = x", Environment: self}, fails: true},
		{name: "wait", shell: "fish", cmd: config.Cmd{Wait: config.WaitInternal{Command: "echo ${P}"}, Environment: self}, fails: true},
		{name: "inverted cond with a fish shebang", shell: "/bin/sh", fails: true,
			cmd: config.Cmd{Script: "true", Condition: "! #!/usr/bin/env fish\ntest ${P} = x", Environment: self}},
		{name: "inverted cond with a sh shebang", shell: "fish",
			cmd: config.Cmd{Script: "true", Condition: "! #!/bin/sh\ntest ${P} = x", Environment: self}},
		{name: "shebang from a variable", shell: "/bin/sh", fails: true,
			cmd: config.Cmd{Script: "#!/usr/bin/env {I}\necho ${P}", Environment: map[string]string{"P": "$P:/opt", "I": "fish"}}},
		{name: "braces added next to a value", shell: "fish", fails: true,
			cmd: config.Cmd{Script: "echo $P$S", Environment: map[string]string{"P": "$P:/opt", "S": "tail"}}},
		{name: "braces in a removed comment", shell: "fish", cmd: config.Cmd{Script: "echo ok # {P}", Environment: self}},
		{name: "fish shebang", shell: "/bin/sh", cmd: config.Cmd{Script: "#!/usr/bin/env fish\necho ${P}", Environment: self}, fails: true},
		{name: "no braces", shell: "fish", cmd: config.Cmd{Script: "echo $P", Environment: self}},
		{name: "braces of another name", shell: "fish", cmd: config.Cmd{Script: "echo ${V}", Environment: map[string]string{"V": "v"}}},
		{name: "sh shebang", shell: "fish", cmd: config.Cmd{Script: "#!/bin/sh\necho ${P}", Environment: self}},
		{name: "other shell", shell: "/bin/sh", cmd: config.Cmd{Script: "echo ${P}", Environment: self}},
		{name: "fish in a directory name", shell: "/opt/fish/bin/sh", cmd: config.Cmd{Script: "echo ${P}", Environment: self}},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			mockExec := &mocks.InterfaceMock{
				RunFunc:    func(context.Context, string, *executor.RunOpts) ([]string, error) { return nil, nil },
				UploadFunc: func(context.Context, string, string, *executor.UpDownOpts) error { return nil },
				DeleteFunc: func(context.Context, string, *executor.DeleteOpts) error { return nil },
			}
			tt.cmd.Name, tt.cmd.SSHShell = "test", tt.shell
			ec := execCmd{exec: mockExec, tsk: &config.Task{Name: "test"}, cmd: tt.cmd}
			run := ec.Script
			if tt.cmd.Wait.Command != "" {
				run = ec.Wait
			}
			_, err := run(t.Context())
			if tt.fails {
				require.ErrorContains(t, err, "fish can't read ${P}, use $P")
				assert.Empty(t, mockExec.RunCalls())
				return
			}
			require.NoError(t, err)
		})
	}
}

func Test_execCmd_checkFishLocalSh(t *testing.T) {
	t.Setenv("SHELL", "/usr/bin/fish")
	ec := execCmd{exec: executor.NewLocal(executor.MakeLogs(false, false, nil)), tsk: &config.Task{Name: "test"},
		cmd: config.Cmd{Name: "test", Script: "true", Condition: "! test {P} = x", LocalShell: "sh",
			Environment: map[string]string{"P": "$P:/opt"}, Options: config.CmdOptions{Local: true}}}
	_, err := ec.Script(t.Context())
	require.NoError(t, err, "sh reads ${P}")

	ec.cmd.LocalShell = ""
	_, err = ec.Script(t.Context())
	require.ErrorContains(t, err, "fish can't read ${P}")

	ec.cmd.LocalShell, ec.cmd.Condition = "/bin/sh", ""
	_, _, _, err = ec.prepScript(t.Context(), &templater{fishErr: "failed"}, "/bin/sh -c 'true'", nil)
	require.NoError(t, err)
}

func Test_execCmd_checkFishCaptured(t *testing.T) {
	t.Setenv("SHELL", "/usr/bin/fish")
	for _, val := range []string{"${NAME}", sqMarker + "a${NAME}"} {
		ec := execCmd{exec: executor.NewLocal(executor.MakeLogs(false, false, nil)), tsk: &config.Task{Name: "test"},
			cmd: config.Cmd{Name: "test", Echo: "ran", Condition: "! true", Captured: map[string]bool{"CAP": true},
				Environment: map[string]string{"CAP": val, "NAME": "n"}, Options: config.CmdOptions{Local: true}}}
		_, err := ec.Echo(t.Context())
		require.ErrorContains(t, err, "fish can't read ${ in the value of CAP")
	}
}

func Test_execCmd_EmptyCondition(t *testing.T) {
	for _, cond := range []string{" ", "!", "! ", "$CHECK", "!{CHECK}", "${CHECK} {CHECK} # note",
		"$CHECK\n{CHECK}", "! $CHECK\n{CHECK}", "#!/bin/sh\n$CHECK\n"} {
		t.Run(cond, func(t *testing.T) {
			outFile := filepath.Join(t.TempDir(), "out")
			ec := execCmd{exec: executor.NewLocal(executor.MakeLogs(false, false, nil)), tsk: &config.Task{Name: "test"},
				cmd: config.Cmd{Name: "test", Script: "touch " + outFile, Condition: cond, Environment: map[string]string{"CHECK": ""}}}
			_, err := ec.Script(t.Context())
			require.ErrorContains(t, err, "empty command")
			assert.NoFileExists(t, outFile)
		})
	}

	t.Run("one empty line of two", func(t *testing.T) {
		outFile := filepath.Join(t.TempDir(), "out")
		ec := execCmd{exec: executor.NewLocal(executor.MakeLogs(false, false, nil)), tsk: &config.Task{Name: "test"},
			cmd: config.Cmd{Name: "test", Script: "touch " + outFile, Condition: "$CHECK\ntrue", Environment: map[string]string{"CHECK": ""}}}
		_, err := ec.Script(t.Context())
		require.NoError(t, err)
		assert.FileExists(t, outFile)
	})
}

func Test_execCmd_prepScriptRemovesPartialFile(t *testing.T) {
	const limitEnv = "SPOT_TEST_FILE_LIMIT"
	if os.Getenv(limitEnv) != "" {
		ec := execCmd{exec: executor.NewLocal(executor.MakeLogs(false, false, nil)), tsk: &config.Task{Name: "test"}}
		_, _, _, err := ec.prepScript(t.Context(), ec.templater(), "", strings.NewReader(strings.Repeat("echo test\n", 500000)))
		require.ErrorContains(t, err, "can't copy script to temporary file")
		return
	}

	dir := t.TempDir()
	child := exec.Command("/bin/sh", "-c", `ulimit -f 2048; exec "$0" -test.run '^Test_execCmd_prepScriptRemovesPartialFile$'`, os.Args[0])
	child.Env = append(os.Environ(), limitEnv+"=1", "TMPDIR="+dir)
	out, err := child.CombinedOutput()
	require.NoError(t, err, string(out))
	files, err := filepath.Glob(filepath.Join(dir, "spot-script*"))
	require.NoError(t, err)
	assert.Empty(t, files)
}

func Test_execCmd_prepScriptQuotesPath(t *testing.T) {
	tbl := []struct{ name, envShell, shell, dir, want string }{
		{name: "default directory", want: `/tmp/\.spot-\d+/spot-script\d+`},
		{name: "plain directory", dir: "/var/tmp/spot", want: `/var/tmp/spot/\.spot-\d+/spot-script\d+`},
		{name: "plain relative directory", dir: "tmp", want: `tmp/\.spot-\d+/spot-script\d+`},
		{name: "directory with a space", dir: "/tmp/a b", want: `''\\''/tmp/a b/\.spot-\d+/spot-script\d+'\\'''`},
		{name: "PowerShell as $SHELL", envShell: "/usr/bin/pwsh", dir: "/tmp/a b", want: `/tmp/a b/\.spot-\d+/spot-script\d+`},
		{name: "PowerShell from --shell", shell: "PowerShell.exe -NoProfile", dir: "/tmp/a b", want: `/tmp/a b/\.spot-\d+/spot-script\d+`},
		{name: "nushell as $SHELL", envShell: "/usr/bin/nu", dir: "/tmp/a b", want: `/tmp/a b/\.spot-\d+/spot-script\d+`},
		{name: "xonsh as $SHELL", envShell: "/usr/bin/xonsh", dir: "/tmp/a b", want: `/tmp/a b/\.spot-\d+/spot-script\d+`},
		{name: "pwsh as a directory of $SHELL", envShell: "/opt/pwsh/bin/sh", dir: "/tmp/a b",
			want: `''\\''/tmp/a b/\.spot-\d+/spot-script\d+'\\'''`},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			mockExec := &mocks.InterfaceMock{
				UploadFunc: func(context.Context, string, string, *executor.UpDownOpts) error { return nil },
			}
			t.Setenv("SHELL", tt.envShell)
			ec := execCmd{exec: mockExec, tsk: &config.Task{Name: "test"}, sshShell: tt.shell, sshTmpDir: tt.dir}
			cmd, _, _, err := ec.prepScript(t.Context(), ec.templater(), "", strings.NewReader("true\ntrue\n"))
			require.NoError(t, err)
			assert.Regexp(t, "^"+cmp.Or(tt.shell, "/bin/sh")+" -c "+tt.want+"$", cmd)
		})
	}
}

func Test_execCmd_ScriptFileKeepsSecretText(t *testing.T) {
	outFile := filepath.Join(t.TempDir(), "out")
	ec := execCmd{exec: executor.NewLocal(executor.MakeLogs(false, false, nil)), tsk: &config.Task{Name: "tsk"},
		cmd: config.Cmd{Name: "test", Script: "printenv S > " + outFile + "\necho {SPOT_TASK} $V >> " + outFile,
			Environment: map[string]string{"V": "v"}, Secrets: map[string]string{"S": "{SPOT_TASK} ${V}"},
			Options: config.CmdOptions{Secrets: []string{"S"}}}}
	_, err := ec.Script(t.Context())
	require.NoError(t, err)
	out, err := os.ReadFile(outFile)
	require.NoError(t, err)
	assert.Equal(t, "{SPOT_TASK} ${V}\ntsk v\n", string(out))
}

func Test_execCmd_WaitLocalMultiline(t *testing.T) {
	for _, sshShell := range []string{"", "/bin/sh"} {
		t.Run("ssh shell "+sshShell, func(t *testing.T) {
			t.Setenv("SHELL", "/bin/sh")
			ec := execCmd{exec: executor.NewLocal(executor.MakeLogs(false, false, nil)), tsk: &config.Task{Name: "test"}, sshShell: sshShell,
				cmd: config.Cmd{Options: config.CmdOptions{Local: true}, Wait: config.WaitInternal{
					Command: "true\necho ready", Timeout: time.Second, CheckDuration: 50 * time.Millisecond}}}
			_, err := ec.Wait(context.Background())
			require.NoError(t, err)
		})
	}
}

func Test_execCmdWithTmp(t *testing.T) {
	testingHostAndPort, teardown := startTestContainer(t)
	defer teardown()

	ctx := context.Background()
	logs := executor.MakeLogs(false, false, nil)
	connector, connErr := executor.NewConnector("testdata/test_ssh_key", time.Second*10, logs)
	require.NoError(t, connErr)
	sess, errSess := connector.Connect(ctx, testingHostAndPort, "my-hostAddr", "test")
	require.NoError(t, errSess)

	extractTmpPath := func(log string) string {
		pattern := `upload\s+\S+\s+to\s+(\S+/tmp/\S+/)`
		re := regexp.MustCompile(pattern)
		match := re.FindStringSubmatch(log)
		if len(match) > 1 {
			return strings.ReplaceAll(match[1], "localhost:", "")
		}
		return ""
	}

	t.Run("multi-line script", func(t *testing.T) {
		wr := bytes.NewBuffer(nil)
		log.SetOutput(io.MultiWriter(wr, os.Stdout))

		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{
			Options: config.CmdOptions{Sudo: true},
			Script:  "echo 'hello world'\n" + "echo 'hello world2'\n" + "echo 'hello world3'\n" + "echo 'hello world4'\n",
		}}
		resp, err := ec.Script(ctx)
		require.NoError(t, err)
		// {script: sh -c /tmp/.spot-8420993611669644288/spot-script1149755050, sudo: true}
		assert.Contains(t, resp.details, " {script: /bin/sh -c /tmp/.spot-")
		assert.Contains(t, resp.details, ", sudo: true}")

		// [INFO] deleted recursively /tmp/.spot-8279767396215533568
		assert.Contains(t, wr.String(), "deleted recursively /tmp/.spot-")

		assert.Contains(t, wr.String(), "> hello world")
		assert.Contains(t, wr.String(), "> hello world2")
		assert.Contains(t, wr.String(), "> hello world3")
		assert.Contains(t, wr.String(), "> hello world4")

		// check if tmp dir removed
		tmpPath := extractTmpPath(wr.String())
		wr.Reset()
		ec = execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{
			Options: config.CmdOptions{Sudo: true},
			Script:  "ls -la " + tmpPath},
		}
		resp, err = ec.Script(ctx)
		require.Error(t, err)
		assert.Contains(t, wr.String(), fmt.Sprintf("cannot access '%s'", tmpPath))
	})

	t.Run("copy a single file with sudo", func(t *testing.T) {
		wr := bytes.NewBuffer(nil)
		log.SetOutput(io.MultiWriter(wr, os.Stdout))

		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{
			Options: config.CmdOptions{Sudo: true},
			Copy:    config.CopyInternal{Source: "testdata/inventory.yml", Dest: "/tmp/inventory.txt"}}}
		resp, err := ec.Copy(ctx)
		require.NoError(t, err)
		assert.Equal(t, " {copy: testdata/inventory.yml -> /tmp/inventory.txt, sudo: true}", resp.details)
		tmpPath := extractTmpPath(wr.String())
		assert.NotEmpty(t, tmpPath)
		t.Logf("tmpPath: %s", tmpPath)

		// check if dest contains file
		wr.Reset()
		ec = execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{
			Script: "ls -la /tmp/inventory.txt"},
		}
		resp, err = ec.Script(ctx)
		require.NoError(t, err)
		assert.Contains(t, wr.String(), "/tmp/inventory.txt")
		assert.Regexp(t, "> -rw-[r-][w-]-[r-][w-]-", wr.String())

		// check if tmp dir removed
		wr.Reset()
		ec = execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{
			Options: config.CmdOptions{Sudo: true},
			Script:  "ls -la " + tmpPath},
		}
		resp, err = ec.Script(ctx)
		require.Error(t, err)
		assert.Contains(t, wr.String(), fmt.Sprintf("cannot access '%s'", tmpPath))
	})

	t.Run("copy a single file into an existing directory with chmod+x", func(t *testing.T) {
		_, err := sess.Run(ctx, "mkdir -p /tmp/chmod-into", nil)
		require.NoError(t, err)
		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{
			Copy: config.CopyInternal{Source: "testdata/inventory.yml", Dest: "/tmp/chmod-into", ChmodX: true}}}
		_, err = ec.Copy(ctx)
		require.NoError(t, err)
		out, err := sess.Run(ctx, "stat -c '%A' /tmp/chmod-into/inventory.yml", nil)
		require.NoError(t, err)
		require.Len(t, out, 1)
		assert.Regexp(t, "^-rwx", out[0], "the copied file should be executable")
	})

	t.Run("copy a single file with sudo into a directory", func(t *testing.T) {
		tbl := []struct {
			name, prep, dst, want string
			mkdir                 bool
		}{
			{name: "existing directory", prep: "mkdir -p /tmp/sudo-into", dst: "/tmp/sudo-into", want: "/tmp/sudo-into/inventory.yml"},
			{name: "new slash-ended directory with mkdir", dst: "/tmp/sudo-new/", want: "/tmp/sudo-new/inventory.yml", mkdir: true},
		}
		for _, tt := range tbl {
			t.Run(tt.name, func(t *testing.T) {
				if tt.prep != "" {
					_, err := sess.Run(ctx, tt.prep, nil)
					require.NoError(t, err)
				}
				ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{
					Options: config.CmdOptions{Sudo: true},
					Copy:    config.CopyInternal{Source: "testdata/inventory.yml", Dest: tt.dst, Mkdir: tt.mkdir}}}
				_, err := ec.Copy(ctx)
				require.NoError(t, err)
				out, err := sess.Run(ctx, "find "+strings.TrimSuffix(tt.dst, "/")+" -type f", nil)
				require.NoError(t, err)
				assert.Equal(t, []string{tt.want}, out)
			})
		}
	})

	t.Run("captured text in a sudo copy", func(t *testing.T) {
		env, captured := map[string]string{"CAP": "v-{NAME}", "NAME": "n"}, map[string]bool{"CAP": true}
		cp := config.CopyInternal{Source: "testdata/inventory.yml", Dest: "/tmp/cap-single-$CAP"}
		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Options: config.CmdOptions{Sudo: true},
			Environment: env, Captured: captured, Copy: cp}}
		_, err := ec.Copy(ctx)
		require.NoError(t, err)

		cp.Dest = "/tmp/cap-list-$CAP"
		ec.cmd.Copy, ec.cmd.MCopy = config.CopyInternal{}, []config.CopyInternal{cp}
		_, err = ec.Mcopy(ctx)
		require.NoError(t, err)

		out, err := sess.Run(ctx, "ls /tmp | grep cap-", nil)
		require.NoError(t, err)
		assert.Equal(t, []string{"cap-list-v-{NAME}", "cap-single-v-{NAME}"}, out)
	})

	t.Run("copy a backslash-escaped single file with sudo into a directory", func(t *testing.T) {
		srcDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(srcDir, "my report.txt"), []byte("report"), 0o644))
		_, err := sess.Run(ctx, "mkdir -p /tmp/sudo-esc", nil)
		require.NoError(t, err)
		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{
			Options: config.CmdOptions{Sudo: true},
			Copy:    config.CopyInternal{Source: srcDir + `/my\ report.txt`, Dest: "/tmp/sudo-esc"}}}
		_, err = ec.Copy(ctx)
		require.NoError(t, err)
		out, err := sess.Run(ctx, "find /tmp/sudo-esc -type f", nil)
		require.NoError(t, err)
		assert.Equal(t, []string{"/tmp/sudo-esc/my report.txt"}, out)
	})

	t.Run("copy a single file with sudo and chmod+x", func(t *testing.T) {
		wr := bytes.NewBuffer(nil)
		log.SetOutput(io.MultiWriter(wr, os.Stdout))

		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{
			Options: config.CmdOptions{Sudo: true},
			Copy:    config.CopyInternal{Source: "testdata/inventory.yml", Dest: "/tmp/inventory.txt", ChmodX: true}}}
		resp, err := ec.Copy(ctx)
		require.NoError(t, err)
		assert.Equal(t, " {copy: testdata/inventory.yml -> /tmp/inventory.txt, sudo: true, chmod: +x}", resp.details)
		tmpPath := extractTmpPath(wr.String())
		assert.NotEmpty(t, tmpPath)
		t.Logf("tmpPath: %s", tmpPath)

		// check if dest contains file
		wr.Reset()
		ec = execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{
			Script: "ls -la /tmp/inventory.txt"},
		}
		resp, err = ec.Script(ctx)
		require.NoError(t, err)
		assert.Contains(t, wr.String(), "/tmp/inventory.txt")
		assert.Regexp(t, "> -rwx[r-][w-]x[r-][w-]x", wr.String(), "file should be executable")

		// check if tmp dir removed
		wr.Reset()
		ec = execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{
			Options: config.CmdOptions{Sudo: true},
			Script:  "ls -la " + tmpPath},
		}
		resp, err = ec.Script(ctx)
		require.Error(t, err)
		assert.Contains(t, wr.String(), fmt.Sprintf("cannot access '%s'", tmpPath))
	})

	t.Run("copy into a directory with sudo and chmod+x makes the files executable", func(t *testing.T) {
		src := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(src, "one.sh"), []byte("one"), 0o644))
		multi := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(multi, "a.sh"), []byte("a"), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(multi, ".b.sh"), []byte("b"), 0o644))
		quoted := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(quoted, "it's a b.sh"), []byte("q"), 0o644))

		tbl := []struct {
			name, src, dst string
			files          []string
		}{
			{name: "single glob match", src: filepath.Join(src, "*.sh"), dst: "/tmp/sudo-chmodx-one", files: []string{"one.sh"}},
			{name: "several glob matches", src: filepath.Join(multi, "*.sh"), dst: "/tmp/sudo-chmodx-multi", files: []string{"a.sh", ".b.sh"}},
			{name: "single glob match with quote and space", src: filepath.Join(quoted, "*.sh"), dst: "/tmp/sudo-chmodx-quoted",
				files: []string{"it's a b.sh"}},
		}
		for _, tt := range tbl {
			t.Run(tt.name, func(t *testing.T) {
				_, err := sess.Run(ctx, "mkdir -p "+tt.dst, nil)
				require.NoError(t, err)
				ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{Options: config.CmdOptions{Sudo: true},
					Copy: config.CopyInternal{Source: tt.src, Dest: tt.dst, ChmodX: true}}}
				_, err = ec.Copy(ctx)
				require.NoError(t, err)
				for _, f := range tt.files {
					out, err := sess.Run(ctx, "stat -c '%A' '"+shellquote.Single(tt.dst+"/"+f)+"'", nil)
					require.NoError(t, err)
					require.Len(t, out, 1)
					assert.Regexp(t, "^-rwx", out[0], f)
				}
			})
		}
	})

	t.Run("copy multiple files with sudo", func(t *testing.T) {
		wr := bytes.NewBuffer(nil)
		log.SetOutput(io.MultiWriter(wr, os.Stdout))

		defer func() {
			_ = os.RemoveAll("/tmp/spot-test-dest")
		}()

		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{
			Options: config.CmdOptions{Sudo: true},
			Copy:    config.CopyInternal{Source: "testdata/*.yml", Dest: "/tmp/spot-test-dest", Mkdir: true}}}
		resp, err := ec.Copy(ctx)
		require.NoError(t, err)
		assert.Equal(t, " {copy: testdata/*.yml -> /tmp/spot-test-dest, sudo: true}", resp.details)
		tmpPath := extractTmpPath(wr.String())
		assert.NotEmpty(t, tmpPath)
		t.Logf("tmpPath: %s", tmpPath)

		// check if dest contains files
		wr.Reset()
		ec = execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{
			Script: "ls -la /tmp/spot-test-dest"},
		}
		resp, err = ec.Script(ctx)
		require.NoError(t, err)
		assert.Contains(t, wr.String(), "inventory.yml")
		assert.Contains(t, wr.String(), "conf.yml")

		// check if tmp dir removed
		wr.Reset()
		ec = execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{
			Options: config.CmdOptions{Sudo: true},
			Script:  "ls -la " + tmpPath},
		}
		resp, err = ec.Script(ctx)
		require.Error(t, err)
		assert.Contains(t, wr.String(), fmt.Sprintf("cannot access '%s'", tmpPath))
	})

	t.Run("copy single file with sudo and mkdir to non-existent directory", func(t *testing.T) {
		// this test verifies the fix for the bug where mkdir: true was ignored
		// when copying a single file (non-wildcard) with sudo: true
		// see: https://github.com/umputun/spot/issues/xxx
		wr := bytes.NewBuffer(nil)
		log.SetOutput(io.MultiWriter(wr, os.Stdout))

		testDir := "/tmp/spot-test-mkdir-sudo-" + fmt.Sprintf("%d", time.Now().UnixNano())
		defer func() {
			sess.Run(ctx, "sudo rm -rf "+testDir, nil)
		}()

		// create a temp source file
		tmpSrc, err := os.CreateTemp("", "spot-test-src-*.txt")
		require.NoError(t, err)
		_, err = tmpSrc.WriteString("test content for mkdir+sudo")
		require.NoError(t, err)
		tmpSrc.Close()
		defer os.Remove(tmpSrc.Name())

		// copy single file with sudo and mkdir to a non-existent directory
		// this was the bug: mkdir was ignored for single files with sudo
		destFile := testDir + "/subdir/test-file.txt"
		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{
			Options: config.CmdOptions{Sudo: true},
			Copy:    config.CopyInternal{Source: tmpSrc.Name(), Dest: destFile, Mkdir: true}}}
		resp, err := ec.Copy(ctx)
		require.NoError(t, err, "copy should succeed with mkdir+sudo creating parent directory")
		assert.Contains(t, resp.details, "sudo: true")

		// verify file was copied
		wr.Reset()
		ec = execCmd{exec: sess, tsk: &config.Task{Name: "test"}, cmd: config.Cmd{
			Options: config.CmdOptions{Sudo: true},
			Script:  "cat " + destFile}}
		_, err = ec.Script(ctx)
		require.NoError(t, err)
		assert.Contains(t, wr.String(), "test content for mkdir+sudo")
	})
}

func Test_execCmd_CopyEmptyDst(t *testing.T) {
	tbl := []struct {
		name string
		cmd  config.Cmd
	}{
		{name: "empty env variable", cmd: config.Cmd{Environment: map[string]string{"DEPLOY_DIR": ""},
			Copy: config.CopyInternal{Source: "testdata/*.yml", Dest: "$DEPLOY_DIR", Direction: "push"}}},
		{name: "no dst", cmd: config.Cmd{Copy: config.CopyInternal{Source: "testdata/*.yml", Direction: "push"}}},
		{name: "no dst with sudo", cmd: config.Cmd{Options: config.CmdOptions{Sudo: true},
			Copy: config.CopyInternal{Source: "testdata/*.yml", Direction: "push"}}},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			mockExec := &mocks.InterfaceMock{
				RunFunc:    func(context.Context, string, *executor.RunOpts) ([]string, error) { return nil, nil },
				UploadFunc: func(context.Context, string, string, *executor.UpDownOpts) error { return nil },
				DeleteFunc: func(context.Context, string, *executor.DeleteOpts) error { return nil },
			}
			ec := execCmd{exec: mockExec, tsk: &config.Task{Name: "test"}, hostAddr: "h1:22", hostName: "h1", cmd: tt.cmd}
			_, err := ec.Copy(context.Background())
			require.ErrorContains(t, err, "empty destination")
			assert.Empty(t, mockExec.UploadCalls())
			assert.Empty(t, mockExec.RunCalls())
		})
	}
}

func Test_execCmd_ScriptAcceptsDeclaredVarsOnly(t *testing.T) {
	tbl := []struct {
		name       string
		cmd        config.Cmd
		out        []string
		vars       map[string]string
		registered map[string]string
	}{
		{name: "nothing declared, printed lines ignored", cmd: config.Cmd{Script: "cat /tmp/app.log"},
			out:  []string{"setvar FOO=$(id)", "setvar PATH=/tmp", "setvar Q;id;R=1"},
			vars: map[string]string{}, registered: map[string]string{}},
		{name: "exported", cmd: config.Cmd{Script: "export FOO=bar\ncat /tmp/app.log"},
			out:  []string{"setvar BAD=1", "setvar FOO=bar"},
			vars: map[string]string{"FOO": "bar"}, registered: map[string]string{}},
		{name: "single-quoted export", cmd: config.Cmd{Script: "export FOO='a$b'"},
			out:  []string{"setvar FOO:SQ=a$b", "setvar BAD:SQ=x"},
			vars: map[string]string{"FOO": sqMarker + "a$b"}, registered: map[string]string{}},
		{name: "own line printed last wins over a spoofed one", cmd: config.Cmd{Script: "export FOO=bar\ncat /tmp/app.log"},
			out:  []string{"setvar FOO=spoofed", "setvar FOO=bar"},
			vars: map[string]string{"FOO": "bar"}, registered: map[string]string{}},
		{name: "registered", cmd: config.Cmd{Script: "VER=1", Register: []string{"VER"}},
			out:  []string{"setvar VER=1", "setvar BAD=1"},
			vars: map[string]string{"VER": "1"}, registered: map[string]string{"VER": "1"}},
		{name: "templated register name", cmd: config.Cmd{Script: "true", Register: []string{"VER_{SPOT_REMOTE_NAME}"}},
			out:  []string{"setvar VER_h1=1"},
			vars: map[string]string{"VER_h1": "1"}, registered: map[string]string{"VER_h1": "1"}},
		{name: "unresolved export name", cmd: config.Cmd{Script: "export VER_{SPOT_REMOTE_NAME}=1\ncat /tmp/app.log"},
			out:  []string{"setvar VER_{SPOT_REMOTE_NAME}=$(id)", "setvar VER_h1=1"},
			vars: map[string]string{"VER_h1": "1"}, registered: map[string]string{}},
		{name: "unresolved register name", cmd: config.Cmd{Script: "cat /tmp/app.log", Register: []string{"VER_{SPOT_REMOTE_NAME}"}},
			out:  []string{"setvar VER_{SPOT_REMOTE_NAME}=$(id)", "setvar VER_h1=1"},
			vars: map[string]string{"VER_h1": "1"}, registered: map[string]string{"VER_h1": "1"}},
		{name: "templated export name", cmd: config.Cmd{Script: "export VER_{SPOT_REMOTE_NAME}=1"},
			out:  []string{"setvar VER_h1=1"},
			vars: map[string]string{"VER_h1": "1"}, registered: map[string]string{}},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			mockExec := &mocks.InterfaceMock{
				RunFunc:    func(context.Context, string, *executor.RunOpts) ([]string, error) { return tt.out, nil },
				UploadFunc: func(context.Context, string, string, *executor.UpDownOpts) error { return nil },
				DeleteFunc: func(context.Context, string, *executor.DeleteOpts) error { return nil },
			}
			ec := execCmd{exec: mockExec, tsk: &config.Task{Name: "test"}, hostAddr: "h1:22", hostName: "h1", cmd: tt.cmd}
			resp, err := ec.Script(context.Background())
			require.NoError(t, err)
			assert.Equal(t, tt.vars, resp.vars)
			assert.Equal(t, tt.registered, resp.registered)
		})
	}
}

func Test_execSecretsFile(t *testing.T) {
	type deps struct {
		run    *mocks.InterfaceMock
		writer *mocks.PrivateWriterMock
		reads  []string
	}
	prep := func(cmd config.Cmd) (*deps, execCmd) {
		d := &deps{}
		d.run = &mocks.InterfaceMock{RunFunc: func(context.Context, string, *executor.RunOpts) ([]string, error) { return nil, nil }}
		d.writer = &mocks.PrivateWriterMock{
			HostVerifiedFunc:     func() bool { return true },
			WritePrivateFileFunc: func(context.Context, string, []byte) error { return nil },
		}
		cmd.Name = "install"
		cmd.SecretsFile = &config.SecretsFileInternal{Dest: "/srv/app/.env", Format: "compose",
			Vars: []config.SecretsFileVar{{Name: "A", Key: "k1"}, {Name: "B", Key: "k2", Field: "id"}}}
		return d, execCmd{exec: d.run, tsk: &config.Task{Name: "test"}, hostAddr: "h1:22", hostName: "h1", cmd: cmd, writer: d.writer,
			secret: func(key string) (string, error) {
				d.reads = append(d.reads, key)
				return map[string]string{"k1": "val$1", "k2": `{"id": "val2"}`}[key], nil
			}}
	}
	ctx := context.Background()

	t.Run("installed", func(t *testing.T) {
		d, ec := prep(config.Cmd{})
		resp, err := ec.SecretsFile(ctx)
		require.NoError(t, err)
		assert.Equal(t, " {secrets_file: /srv/app/.env, vars: 2}", resp.details)
		assert.Empty(t, resp.verbose)
		require.Len(t, d.writer.WritePrivateFileCalls(), 1)
		assert.Equal(t, "/srv/app/.env", d.writer.WritePrivateFileCalls()[0].Remote)
		assert.Equal(t, "A=\"val\\$1\"\nB=\"val2\"\n", string(d.writer.WritePrivateFileCalls()[0].Content))
		assert.Empty(t, d.run.RunCalls(), "no shell involved")
	})

	t.Run("value refused by plain format", func(t *testing.T) {
		d, ec := prep(config.Cmd{})
		ec.cmd.SecretsFile.Format = ""
		_, err := ec.SecretsFile(ctx)
		require.ErrorContains(t, err, `variable "A", secret "k1": value has characters not allowed in plain format`)
		assert.NotContains(t, err.Error(), "val$1")
		assert.Empty(t, d.writer.WritePrivateFileCalls())
	})

	t.Run("dst and keys not templated", func(t *testing.T) {
		d, ec := prep(config.Cmd{Environment: map[string]string{"k1": "other"}})
		ec.cmd.SecretsFile.Dest = "/srv/$k1/.env"
		ec.cmd.SecretsFile.Vars = []config.SecretsFileVar{{Name: "A", Key: "$k1"}, {Name: "B", Key: "{SPOT_REMOTE_HOST}"}}
		ec.secret = func(key string) (string, error) {
			d.reads = append(d.reads, key)
			return "val", nil
		}
		_, err := ec.SecretsFile(ctx)
		require.NoError(t, err)
		assert.Equal(t, "/srv/$k1/.env", d.writer.WritePrivateFileCalls()[0].Remote)
		assert.Equal(t, []string{"$k1", "{SPOT_REMOTE_HOST}"}, d.reads)
	})

	t.Run("dry run", func(t *testing.T) {
		d, ec := prep(config.Cmd{Condition: "true"})
		ec.dry, ec.writer = true, nil
		resp, err := ec.SecretsFile(ctx)
		require.NoError(t, err)
		assert.Equal(t, " {secrets_file: /srv/app/.env, vars: 2}", resp.details)
		assert.Empty(t, d.reads)
		assert.Empty(t, d.run.RunCalls())
	})

	t.Run("no connection", func(t *testing.T) {
		d, ec := prep(config.Cmd{Condition: "true"})
		ec.writer = nil
		_, err := ec.SecretsFile(ctx)
		require.EqualError(t, err, "can't install secrets file /srv/app/.env, it needs a remote host")
		assert.Empty(t, d.reads)
		assert.Empty(t, d.run.RunCalls())
	})

	t.Run("host not verified", func(t *testing.T) {
		d, ec := prep(config.Cmd{Condition: "true"})
		d.writer.HostVerifiedFunc = func() bool { return false }
		_, err := ec.SecretsFile(ctx)
		require.EqualError(t, err, "can't install secrets file /srv/app/.env on h1:22, it requires --known-hosts")
		assert.Empty(t, d.reads)
		assert.Empty(t, d.run.RunCalls())
		assert.Empty(t, d.writer.WritePrivateFileCalls())
	})

	t.Run("condition passed", func(t *testing.T) {
		d, ec := prep(config.Cmd{Condition: "test -f /srv/app/compose.yml"})
		_, err := ec.SecretsFile(ctx)
		require.NoError(t, err)
		assert.Len(t, d.run.RunCalls(), 1)
		assert.Len(t, d.writer.WritePrivateFileCalls(), 1)
	})

	t.Run("condition failed", func(t *testing.T) {
		d, ec := prep(config.Cmd{Condition: "test -f /srv/app/compose.yml"})
		d.run.RunFunc = func(context.Context, string, *executor.RunOpts) ([]string, error) { return nil, errors.New("oh my") }
		resp, err := ec.SecretsFile(ctx)
		require.NoError(t, err)
		assert.Equal(t, " {skip: install}", resp.details)
		assert.Empty(t, d.reads)
		assert.Empty(t, d.writer.WritePrivateFileCalls())
	})

	t.Run("on_exit", func(t *testing.T) {
		tbl := []struct {
			name                string
			verified, firstCond bool
			err                 string
			calls               []string
		}{
			{name: "condition passed", verified: true, firstCond: true, calls: []string{"cond", "exit"}},
			{name: "condition failed", verified: true, firstCond: false, calls: []string{"cond"}},
			{name: "host not verified with condition true at the end", firstCond: true, err: "requires --known-hosts", calls: []string{"cond", "exit"}},
			{name: "host not verified with condition false at the end", firstCond: false, err: "requires --known-hosts", calls: []string{"cond"}},
		}
		for _, tt := range tbl {
			t.Run(tt.name, func(t *testing.T) {
				d, ec := prep(config.Cmd{Condition: "check it", OnExit: "clean up"})
				d.writer.HostVerifiedFunc = func() bool { return tt.verified }
				cond, calls := tt.firstCond, []string{}
				d.run.RunFunc = func(_ context.Context, c string, _ *executor.RunOpts) ([]string, error) {
					if strings.Contains(c, "clean up") {
						calls = append(calls, "exit")
						return nil, nil
					}
					calls = append(calls, "cond")
					passed := cond
					cond = !cond
					if !passed {
						return nil, errors.New("oh my")
					}
					return nil, nil
				}
				resp, err := (&Process{}).execCommand(ctx, ec)
				if tt.err != "" {
					require.ErrorContains(t, err, tt.err)
				} else {
					require.NoError(t, err)
				}
				if resp.onExit.cmd.Name != "" {
					_, err = resp.onExit.Script(ctx)
					require.NoError(t, err)
				}
				assert.Equal(t, tt.calls, calls)
			})
		}
	})

	t.Run("provider failed", func(t *testing.T) {
		d, ec := prep(config.Cmd{})
		ec.secret = func(string) (string, error) { return "", errors.New("oh my") }
		_, err := ec.SecretsFile(ctx)
		require.EqualError(t, err, `can't make secrets file /srv/app/.env for h1:22: variable "A", secret "k1": oh my`)
		var execErr *execCmdErr
		require.ErrorAs(t, err, &execErr)
		assert.Empty(t, d.writer.WritePrivateFileCalls())
	})

	t.Run("write failed", func(t *testing.T) {
		d, ec := prep(config.Cmd{})
		d.writer.WritePrivateFileFunc = func(context.Context, string, []byte) error { return errors.New("oh my") }
		_, err := ec.SecretsFile(ctx)
		require.EqualError(t, err, "can't install secrets file on h1:22: oh my")
	})

	t.Run("canceled between keys", func(t *testing.T) {
		cctx, cancel := context.WithCancel(ctx)
		defer cancel()
		d, ec := prep(config.Cmd{})
		read := ec.secret
		ec.secret = func(key string) (string, error) {
			cancel()
			return read(key)
		}
		_, err := ec.SecretsFile(cctx)
		require.ErrorContains(t, err, context.Canceled.Error())
		assert.Equal(t, []string{"k1"}, d.reads)
		assert.Empty(t, d.writer.WritePrivateFileCalls())
	})

	t.Run("same values on all hosts and in all tasks, one read per key", func(t *testing.T) {
		n := 0
		provider := &cmocks.SecretsProviderMock{GetFunc: func(key string) (string, error) {
			n++
			return fmt.Sprintf(`{"id": "%s-%d"}`, key, n), nil
		}}
		fname := filepath.Join(t.TempDir(), "spot.yml")
		require.NoError(t, os.WriteFile(fname, []byte("tasks: [{name: t1, commands: [{script: echo 1}]}]\n"), 0o600))
		pbook, err := config.New(fname, nil, provider)
		require.NoError(t, err)

		contents := map[string]bool{}
		for range 4 {
			d, ec := prep(config.Cmd{})
			ec.secret = pbook.Secret
			_, err := ec.SecretsFile(ctx)
			require.NoError(t, err)
			contents[string(d.writer.WritePrivateFileCalls()[0].Content)] = true
		}
		assert.Len(t, contents, 1)
		assert.Len(t, provider.GetCalls(), 2)
	})
}

func Test_execCmd_prepScript(t *testing.T) {
	testingHostAndPort, teardown := startTestContainer(t)
	defer teardown()

	ctx := context.Background()
	logs := executor.MakeLogs(false, false, nil)
	connector, connErr := executor.NewConnector("testdata/test_ssh_key", time.Second*10, logs)
	require.NoError(t, connErr)
	sess, errSess := connector.Connect(ctx, testingHostAndPort, "my-host", "test")
	require.NoError(t, errSess)

	t.Run("single line command, no temp files", func(t *testing.T) {
		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}}
		cmd, script, teardown, err := ec.prepScript(ctx, ec.templater(), "echo hello", nil)
		require.NoError(t, err)
		assert.Equal(t, "echo hello", cmd)
		assert.Empty(t, script)
		assert.Nil(t, teardown)
	})

	t.Run("multiline script with temp files", func(t *testing.T) {
		input := "#!/bin/sh\necho 'line 1'\necho 'line 2'\n"
		ec := execCmd{exec: sess, tsk: &config.Task{Name: "test"}}

		// capture log output
		var buf bytes.Buffer
		log.SetOutput(&buf)
		defer log.SetOutput(os.Stdout)

		cmd, _, teardown, err := ec.prepScript(ctx, ec.templater(), "", bytes.NewBufferString(input))
		require.NoError(t, err)
		require.NotNil(t, teardown)
		defer teardown()

		// verify command format
		assert.Contains(t, cmd, "/bin/sh -c /tmp/.spot-")

		// verify script content matches input
		remotePath := strings.Split(cmd, " ")[2]
		out, err := sess.Run(ctx, fmt.Sprintf("cat %s", remotePath), nil)
		require.NoError(t, err)
		assert.Equal(t, input, strings.Join(out, "\n")+"\n")

		// verify local temp file was removed (check logs)
		assert.Contains(t, buf.String(), "[DEBUG] removed local temp script")
	})

	t.Run("failed upload cleanup", func(t *testing.T) {
		// create invalid executor that will fail on upload
		invalidSess := &executor.Remote{} // this will fail on upload

		// capture log output
		var buf bytes.Buffer
		log.SetOutput(&buf)
		defer log.SetOutput(os.Stdout)

		ec := execCmd{exec: invalidSess, tsk: &config.Task{Name: "test"}}
		_, _, _, err := ec.prepScript(ctx, ec.templater(), "", bytes.NewBufferString("echo test"))
		require.Error(t, err)

		// verify local temp file was removed even on error (check logs)
		assert.Contains(t, buf.String(), "[DEBUG] removed local temp script")
	})
}

func Test_execCmd_uniqueTmp(t *testing.T) {
	t.Run("default tmp location", func(t *testing.T) {
		ec := &execCmd{}
		tmp1 := ec.uniqueTmp("/tmp/.spot-")
		tmp2 := ec.uniqueTmp("/tmp/.spot-")
		t.Logf("tmp1: %s, tmp2: %s", tmp1, tmp2)

		require.NotEqual(t, tmp1, tmp2, "uniqueTmp should generate unique temporary directory names")
		require.True(t, strings.HasPrefix(tmp1, "/tmp/.spot-"), "uniqueTmp should use the provided prefix")
		require.True(t, strings.HasPrefix(tmp2, "/tmp/.spot-"), "uniqueTmp should use the provided prefix")
	})

	t.Run("custom tmp location", func(t *testing.T) {
		ec := &execCmd{sshTmpDir: "/custom/tmp"}
		tmp := ec.uniqueTmp("/tmp/.spot-")
		t.Logf("tmp: %s", tmp)

		require.True(t, strings.HasPrefix(tmp, "/custom/tmp/.spot-"), "uniqueTmp should use the custom temporary directory")
	})
}

func Test_execCmd_wrapWithSudo(t *testing.T) {
	t.Run("no sudo", func(t *testing.T) {
		ec := &execCmd{
			cmd: config.Cmd{Options: config.CmdOptions{Sudo: false}},
		}
		result := ec.wrapWithSudo("ls -la")
		assert.Equal(t, "ls -la", result, "command should not be wrapped when sudo is false")
	})

	t.Run("sudo without password", func(t *testing.T) {
		ec := &execCmd{
			cmd: config.Cmd{Options: config.CmdOptions{Sudo: true}},
		}
		result := ec.wrapWithSudo("ls -la")
		assert.Equal(t, "sudo ls -la", result, "command should be wrapped with sudo when no password")
	})

	t.Run("sudo with password secret key but no secrets loaded", func(t *testing.T) {
		ec := &execCmd{
			cmd: config.Cmd{
				Options: config.CmdOptions{Sudo: true, SudoPassword: "my_sudo_key"},
			},
		}
		result := ec.wrapWithSudo("ls -la")
		assert.Equal(t, "sudo ls -la", result, "should fallback to passwordless sudo when secrets not loaded")
	})

	t.Run("sudo with password from secrets", func(t *testing.T) {
		ec := &execCmd{
			cmd: config.Cmd{
				Options: config.CmdOptions{Sudo: true, SudoPassword: "my_sudo_key"},
				Secrets: map[string]string{"my_sudo_key": "secret123"},
			},
		}
		result := ec.wrapWithSudo("ls -la")
		assert.Equal(t, "printf '%s\\n' 'secret123' | sudo -S ls -la", result,
			"command should be wrapped with sudo -S and password piping")
	})

	t.Run("sudo with empty password in secrets", func(t *testing.T) {
		ec := &execCmd{
			cmd: config.Cmd{
				Options: config.CmdOptions{Sudo: true, SudoPassword: "my_sudo_key"},
				Secrets: map[string]string{"my_sudo_key": ""},
			},
		}
		result := ec.wrapWithSudo("ls -la")
		assert.Equal(t, "sudo ls -la", result, "should fallback to passwordless sudo when password is empty")
	})

	t.Run("sudo with password containing single quotes", func(t *testing.T) {
		ec := &execCmd{
			cmd: config.Cmd{
				Options: config.CmdOptions{Sudo: true, SudoPassword: "my_sudo_key"},
				Secrets: map[string]string{"my_sudo_key": "pass'word"},
			},
		}
		result := ec.wrapWithSudo("ls -la")
		assert.Equal(t, "printf '%s\\n' 'pass'\\''word' | sudo -S ls -la", result,
			"password with single quotes should be properly escaped")
	})

	t.Run("sudo with password containing backslashes", func(t *testing.T) {
		ec := &execCmd{
			cmd: config.Cmd{
				Options: config.CmdOptions{Sudo: true, SudoPassword: "my_sudo_key"},
				Secrets: map[string]string{"my_sudo_key": `pa\\ss\`},
			},
		}
		result := strings.ReplaceAll(ec.wrapWithSudo("true"), " | sudo -S true", "")
		for _, shell := range []string{"sh", "bash", "dash", "zsh", "fish"} {
			t.Run(shell, func(t *testing.T) {
				path, err := exec.LookPath(shell)
				if err != nil {
					t.Skipf("%s is not installed", shell)
				}
				out, err := exec.Command(path, "-c", result).Output()
				require.NoError(t, err)
				assert.Equal(t, `pa\\ss\`+"\n", string(out))
			})
		}
	})

	t.Run("sudo with password containing multiple special chars", func(t *testing.T) {
		ec := &execCmd{
			cmd: config.Cmd{
				Options: config.CmdOptions{Sudo: true, SudoPassword: "my_sudo_key"},
				Secrets: map[string]string{"my_sudo_key": "p'a's's'w'o'r'd'"},
			},
		}
		result := ec.wrapWithSudo("ls -la")
		assert.Equal(t, "printf '%s\\n' 'p'\\''a'\\''s'\\''s'\\''w'\\''o'\\''r'\\''d'\\''' | sudo -S ls -la", result,
			"password with multiple single quotes should be properly escaped")
	})
}

func TestProcessRegisterWithTemplateVars(t *testing.T) {
	task := &config.Task{Name: "test_task"}

	// test normal registration without templates
	t.Run("regular register", func(t *testing.T) {
		cmd := execCmd{
			cmd: config.Cmd{
				Script:   "export MY_VAR=test",
				Register: []string{"MY_VAR"},
			},
			hostAddr: "192.168.1.10:22",
			hostName: "hostA",
			tsk:      task,
		}

		out := []string{"setvar MY_VAR=test"}
		resp := execCmdResp{
			vars:       make(map[string]string),
			registered: make(map[string]string),
		}

		// process the setvar line like in Script method
		for _, line := range out {
			if !strings.HasPrefix(line, "setvar ") {
				continue
			}
			parts := strings.SplitN(strings.TrimPrefix(line, "setvar"), "=", 2)
			if len(parts) != 2 {
				continue
			}
			key, val := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
			resp.vars[key] = val

			// process register values with templating
			for _, registerVar := range cmd.cmd.Register {
				// apply template substitution for register variables
				tmpl := templater{
					hostAddr: cmd.hostAddr,
					hostName: cmd.hostName,
					task:     cmd.tsk,
					command:  cmd.cmd.Name,
					env:      cmd.cmd.Environment,
				}

				processedRegister := tmpl.apply(registerVar)

				// if the key matches (either original or templated), register it
				if key == registerVar || key == processedRegister {
					resp.registered[key] = val
					break
				}
			}
		}

		assert.Equal(t, "test", resp.vars["MY_VAR"])
		assert.Equal(t, "test", resp.registered["MY_VAR"])
	})

	// test with template variable in register
	t.Run("register with template var", func(t *testing.T) {
		cmd := execCmd{
			cmd: config.Cmd{
				Script:   "export MY_VAR_192.168.1.10=test",
				Register: []string{"MY_VAR_{SPOT_REMOTE_ADDR}"},
			},
			hostAddr: "192.168.1.10:22",
			hostName: "hostA",
			tsk:      task,
		}

		out := []string{"setvar MY_VAR_192.168.1.10=test"}
		resp := execCmdResp{
			vars:       make(map[string]string),
			registered: make(map[string]string),
		}

		// process the setvar line like in Script method
		for _, line := range out {
			if !strings.HasPrefix(line, "setvar ") {
				continue
			}
			parts := strings.SplitN(strings.TrimPrefix(line, "setvar"), "=", 2)
			if len(parts) != 2 {
				continue
			}
			key, val := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
			resp.vars[key] = val

			// process register values with templating
			for _, registerVar := range cmd.cmd.Register {
				// apply template substitution for register variables
				tmpl := templater{
					hostAddr: cmd.hostAddr,
					hostName: cmd.hostName,
					task:     cmd.tsk,
					command:  cmd.cmd.Name,
					env:      cmd.cmd.Environment,
				}

				processedRegister := tmpl.apply(registerVar)
				t.Logf("Original register var: %s, Processed: %s, Key: %s", registerVar, processedRegister, key)

				// if the key matches (either original or templated), register it
				if key == registerVar || key == processedRegister {
					resp.registered[key] = val
					break
				}
			}
		}

		assert.Equal(t, "test", resp.vars["MY_VAR_192.168.1.10"])
		assert.Equal(t, "test", resp.registered["MY_VAR_192.168.1.10"], "Should match processed register var")
	})

	// test with environment variable in register
	t.Run("register with env var", func(t *testing.T) {
		cmd := execCmd{
			cmd: config.Cmd{
				Script:      "export VAR_production=env-value",
				Register:    []string{"VAR_{ENV_TYPE}"},
				Environment: map[string]string{"ENV_TYPE": "production"},
			},
			hostAddr: "192.168.1.10:22",
			hostName: "hostA",
			tsk:      task,
		}

		out := []string{"setvar VAR_production=env-value"}
		resp := execCmdResp{
			vars:       make(map[string]string),
			registered: make(map[string]string),
		}

		// process the setvar line like in Script method
		for _, line := range out {
			if !strings.HasPrefix(line, "setvar ") {
				continue
			}
			parts := strings.SplitN(strings.TrimPrefix(line, "setvar"), "=", 2)
			if len(parts) != 2 {
				continue
			}
			key, val := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
			resp.vars[key] = val

			// process register values with templating
			for _, registerVar := range cmd.cmd.Register {
				// apply template substitution for register variables
				tmpl := templater{
					hostAddr: cmd.hostAddr,
					hostName: cmd.hostName,
					task:     cmd.tsk,
					command:  cmd.cmd.Name,
					env:      cmd.cmd.Environment,
				}

				processedRegister := tmpl.apply(registerVar)
				t.Logf("Original register var: %s, Processed: %s, Key: %s", registerVar, processedRegister, key)

				// if the key matches (either original or templated), register it
				if key == registerVar || key == processedRegister {
					resp.registered[key] = val
					break
				}
			}
		}

		assert.Equal(t, "env-value", resp.vars["VAR_production"])
		assert.Equal(t, "env-value", resp.registered["VAR_production"], "Should match processed register var with ENV substitution")
	})
}

func Test_shellProtectedRe(t *testing.T) {
	tbl := []struct{ name, dst, left string }{
		{name: "plain", dst: "/srv/a b", left: "/srv/a b"},
		{name: "apostrophe in fish quotes", dst: `'/srv/owner\'s files/x'`, left: ""},
		{name: "apostrophe in posix quotes", dst: `'/srv/owner'\''s files/x'`, left: ""},
		{name: "posix quotes end at a backslash", dst: `'/srv/a\' b`, left: " b"},
		{name: "fish substitution", dst: "/srv/(echo a b)/x", left: "/srv//x"},
		{name: "nested substitution", dst: `/srv/$(printf '%s/%s' "$(pwd)" rel)/x y`, left: "/srv/$/x y"},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.left, shellProtectedRe.ReplaceAllString(tt.dst, ""))
		})
	}
}
