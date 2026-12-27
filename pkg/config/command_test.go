package config

import (
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestCmd_GetScript(t *testing.T) {
	testCases := []struct {
		name             string
		cmd              *Cmd
		expectedScript   string
		expectedContents []string
	}{
		{
			name: "single line command without environment variables",
			cmd: &Cmd{
				Script: "echo Hello, World!",
			},
			expectedScript:   `/bin/sh -c 'echo Hello, World!'`,
			expectedContents: nil,
		},
		{
			name: "multiline command without environment variables",
			cmd: &Cmd{
				Script: `echo 'Hello, World!'
echo 'Goodbye, World!'`,
			},
			expectedScript: "",
			expectedContents: []string{
				"#!/bin/sh",
				"set -e",
				"echo 'Hello, World!'",
				"echo 'Goodbye, World!'",
			},
		},
		{
			name: "multiline command without environment variables",
			cmd: &Cmd{
				Script: `echo 'Hello, World!'
echo 'Goodbye, World!'`,
			},
			expectedScript: "",
			expectedContents: []string{
				"#!/bin/sh",
				"set -e",
				"echo 'Hello, World!'",
				"echo 'Goodbye, World!'",
			},
		},
		{
			name: "multiline command with exports",
			cmd: &Cmd{
				Script: `echo 'Hello, World!'
export FOO='bar'
echo 'Goodbye, World!'
 echo "with space"
export BAR='foo'`,
			},
			expectedScript: "",
			expectedContents: []string{
				"#!/bin/sh",
				"set -e",
				"echo 'Hello, World!'",
				"export FOO='bar'",
				"echo 'Goodbye, World!'",
				" echo \"with space\"",
				"export BAR='foo'",
				"",
				"(exit \"$?\") || exit \"$?\"",
				"echo \"setvar FOO:SQ=${FOO}\"",
				"echo \"setvar BAR:SQ=${BAR}\"",
			},
		},
		{
			name: "multiline command with empty exports",
			cmd: &Cmd{
				Script: `echo 'Hello, World!'
export
echo 'Goodbye, World!'
export BAR
export FOO='bar'
  export BAZ='qux'`,
			},
			expectedScript: "",
			expectedContents: []string{
				"#!/bin/sh",
				"set -e",
				"echo 'Hello, World!'",
				"export",
				"echo 'Goodbye, World!'",
				"export BAR",
				"export FOO='bar'",
				"  export BAZ='qux'",
				"",
				"(exit \"$?\") || exit \"$?\"",
				"echo \"setvar FOO:SQ=${FOO}\"",
				"echo \"setvar BAZ:SQ=${BAZ}\"",
			},
		},
		{
			name: "multiline command with shebang on non-first line",
			cmd: &Cmd{
				Script: `echo 'Hello, World!'
#!/bin/bash
export
echo 'Goodbye, World!'
export BAR
export FOO='bar'`,
			},
			expectedScript: "",
			expectedContents: []string{
				"#!/bin/sh",
				"set -e",
				"echo 'Hello, World!'",
				"#!/bin/bash",
				"export",
				"echo 'Goodbye, World!'",
				"export BAR",
				"export FOO='bar'",
				"",
				"(exit \"$?\") || exit \"$?\"",
				"echo \"setvar FOO:SQ=${FOO}\"",
			},
		},
		{
			name: "multiline command with shebang on second line, but after initial empty line",
			cmd: &Cmd{
				Script: `
#!/bin/bash
echo 'Hello, World!'
export
echo 'Goodbye, World!'
export BAR
export FOO='bar'`,
			},
			expectedScript: "",
			expectedContents: []string{
				"#!/bin/bash",
				"set -e",
				"echo 'Hello, World!'",
				"export",
				"echo 'Goodbye, World!'",
				"export BAR",
				"export FOO='bar'",
				"",
				"(exit \"$?\") || exit \"$?\"",
				"echo \"setvar FOO:SQ=${FOO}\"",
			},
		},
		{
			name: "single line command with environment variables",
			cmd: &Cmd{
				Script: "echo $GREETING",
				Environment: map[string]string{
					"GREETING": "Hello, World!",
				},
			},
			expectedScript:   `/bin/sh -c 'export GREETING="Hello, World!"; echo $GREETING'`,
			expectedContents: nil,
		},
		{
			name: "multiline command with environment variables",
			cmd: &Cmd{
				Script: `echo $GREETING
echo $FAREWELL`,
				Environment: map[string]string{
					"GREETING": "Hello, World!",
					"FAREWELL": "Goodbye, World!",
				},
			},
			expectedScript: "",
			expectedContents: []string{
				"#!/bin/sh",
				"set -e",
				`export FAREWELL="Goodbye, World!"`,
				`export GREETING="Hello, World!"`,
				"echo $GREETING",
				"echo $FAREWELL",
			},
		},
		{
			name: "multiline command with comments",
			cmd: &Cmd{
				Script: `# This is a comment
echo 'Hello, World!' # Inline comment
# Another comment
echo 'Goodbye, World!'`,
			},
			expectedScript: "",
			expectedContents: []string{
				"#!/bin/sh",
				"set -e",
				"# This is a comment",
				"echo 'Hello, World!' # Inline comment",
				"# Another comment",
				"echo 'Goodbye, World!'",
			},
		},
		{
			name: "Empty script",
			cmd: &Cmd{
				Script: "",
			},
			expectedScript:   "",
			expectedContents: nil,
		},
		{
			name: "single line command with export",
			cmd: &Cmd{
				Script: "export GREETING='Hello, World!'",
			},
			expectedScript: "",
			expectedContents: []string{
				"#!/bin/sh",
				"set -e",
				"export GREETING='Hello, World!'",
				"",
				"(exit \"$?\") || exit \"$?\"",
				"echo \"setvar GREETING:SQ=${GREETING}\"",
			},
		},
		{
			name: "single line with register",
			cmd: &Cmd{
				Script: `echo 'Hello, World!'
echo 'Goodbye, World!'`,
				Register: []string{"foo"},
			},
			expectedScript: "",
			expectedContents: []string{
				"#!/bin/sh",
				"set -e",
				"echo 'Hello, World!'",
				"echo 'Goodbye, World!'",
				"",
				"(exit \"$?\") || exit \"$?\"",
				"echo setvar foo=${foo}",
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			script, reader := tc.cmd.GetScript(envOf(tc.cmd.Environment), asIs)
			assert.Equal(t, tc.expectedScript, script)
			if reader != nil {
				contents, err := io.ReadAll(reader)
				require.NoError(t, err)
				lines := strings.Split(string(contents), "\n")
				assert.Equal(t, tc.expectedContents, lines[:len(lines)-1])
			} else {
				assert.Nil(t, tc.expectedContents)
			}
		})
	}
}

func asIs(s string) string { return s }

func envOf(vars map[string]string) (res []string) {
	for _, name := range slices.Sorted(maps.Keys(vars)) {
		res = append(res, fmt.Sprintf("%s=%q", name, vars[name]))
	}
	return res
}

func TestCmd_getScriptCommand(t *testing.T) {
	c, err := New("testdata/f1.yml", nil, nil)
	require.NoError(t, err)
	t.Logf("%+v", c)
	assert.Len(t, c.Tasks, 1, "single task")

	t.Run("script", func(t *testing.T) {
		cmd := c.Tasks[0].Commands[3]
		assert.Equal(t, "git", cmd.Name, "name")
		res, rdr := cmd.GetScript(envOf(cmd.Environment), asIs)
		assert.Empty(t, res)
		script, err := io.ReadAll(rdr)
		require.NoError(t, err)
		assert.Equal(t, `#!/bin/sh
set -e
git clone https://example.com/remark42.git /srv || true # clone if doesn't exists, but don't fail if exists
cd /srv
git pull

`, string(script))
	})

	t.Run("no-script", func(t *testing.T) {
		cmd := c.Tasks[0].Commands[1]
		assert.Equal(t, "copy configuration", cmd.Name)
		res := cmd.scriptCommand(cmd.Script, envOf(cmd.Environment), asIs)
		assert.Empty(t, res)
	})

	t.Run("script with env", func(t *testing.T) {
		cmd := c.Tasks[0].Commands[4]
		assert.Equal(t, "docker", cmd.Name)
		res, rdr := cmd.GetScript(envOf(cmd.Environment), asIs)
		assert.Empty(t, res)
		script, err := io.ReadAll(rdr)
		require.NoError(t, err)
		assert.Equal(t, `#!/bin/sh
set -e
export BAR="qux"
export FOO="bar"
docker pull umputun/remark42:latest
docker stop remark42 || true
docker rm remark42 || true
docker run -d --name remark42 -p 8080:8080 umputun/remark42:latest

`, string(script))
	})
}

func TestCmd_scriptCommandExportsSecrets(t *testing.T) {
	t.Run("child process sees the secret", func(t *testing.T) {
		cmd := &Cmd{Secrets: map[string]string{"SPOT_SEC": "val1"}, Options: CmdOptions{Secrets: []string{"SPOT_SEC"}}}
		out, err := exec.Command("/bin/sh", "-c", cmd.scriptCommand("printenv SPOT_SEC", envOf(cmd.Environment), asIs)).Output()
		require.NoError(t, err)
		assert.Equal(t, "val1\n", string(out))
	})

	t.Run("key that is not a shell name is not exported", func(t *testing.T) {
		cmd := &Cmd{Secrets: map[string]string{"deploy/sudo-password": "pw"}, Options: CmdOptions{Secrets: []string{"deploy/sudo-password"}}}
		res := cmd.scriptCommand("echo ran", envOf(cmd.Environment), asIs)
		assert.Equal(t, `/bin/sh -c 'echo ran'`, res)
	})

	t.Run("script file skips a key that is not a shell name", func(t *testing.T) {
		cmd := &Cmd{Secrets: map[string]string{"deploy/sudo-password": "pw", "SPOT_SEC": "val1"},
			Options: CmdOptions{Secrets: []string{"deploy/sudo-password", "SPOT_SEC"}}}
		script, err := io.ReadAll(cmd.scriptFile("echo line 1\nprintenv SPOT_SEC", nil, envOf(cmd.Environment), asIs))
		require.NoError(t, err)
		assert.NotContains(t, string(script), "deploy/sudo-password")
		out, err := exec.Command("/bin/sh", "-c", string(script)).Output()
		require.NoError(t, err)
		assert.Equal(t, "line 1\nval1\n", string(out))
	})

	t.Run("key with an equals sign is not exported", func(t *testing.T) {
		cmd := &Cmd{Environment: map[string]string{"TOKEN": "expected"}, Secrets: map[string]string{"TOKEN=prod": "secret"},
			Options: CmdOptions{Secrets: []string{"TOKEN=prod"}}}
		out, err := exec.Command("/bin/sh", "-c", cmd.scriptCommand("printenv TOKEN", envOf(cmd.Environment), asIs)).Output()
		require.NoError(t, err)
		assert.Equal(t, "expected\n", string(out))

		script, err := io.ReadAll(cmd.scriptFile("echo line 1\nprintenv TOKEN", nil, envOf(cmd.Environment), asIs))
		require.NoError(t, err)
		out, err = exec.Command("/bin/sh", "-c", string(script)).Output()
		require.NoError(t, err)
		assert.Equal(t, "line 1\nexpected\n", string(out))
	})
}

func TestCmd_isShellName(t *testing.T) {
	tbl := []struct {
		in   string
		want bool
	}{
		{"DB_PASS", true}, {"_x1", true}, {"a", true}, {"", false}, {"1abc", false},
		{"deploy/sudo-password", false}, {"my-key", false}, {"a.b", false},
	}
	cmd := &Cmd{}
	for _, tt := range tbl {
		t.Run(tt.in, func(t *testing.T) {
			assert.Equal(t, tt.want, cmd.isShellName(tt.in))
		})
	}
}

func TestCmd_secretsReachShellUnchanged(t *testing.T) {
	secret := "Xk9$Lm2#q\"x`id`\\"
	cmd := &Cmd{Secrets: map[string]string{"DB_PASS": secret}, Options: CmdOptions{Secrets: []string{"DB_PASS"}}}

	t.Run("single line", func(t *testing.T) {
		script := cmd.scriptCommand(`printf %s "$DB_PASS"`, envOf(cmd.Environment), asIs)
		out, err := exec.Command("/bin/sh", "-c", script).Output()
		require.NoError(t, err)
		assert.Equal(t, secret, string(out))
	})

	t.Run("script file", func(t *testing.T) {
		script, err := io.ReadAll(cmd.scriptFile("printf %s \"$DB_PASS\"\necho", nil, envOf(cmd.Environment), asIs))
		require.NoError(t, err)
		out, err := exec.Command("/bin/sh", "-c", string(script)).Output()
		require.NoError(t, err)
		assert.Equal(t, secret+"\n", string(out))
	})

	t.Run("single line under fish, as a local command with a fish shell runs it", func(t *testing.T) {
		fish, err := exec.LookPath("fish")
		if err != nil {
			t.Skip("fish is not installed")
		}
		fishCmd := &Cmd{LocalShell: fish, Secrets: cmd.Secrets, Options: CmdOptions{Local: true, Secrets: []string{"DB_PASS"}}}
		script := fishCmd.scriptCommand(`printf %s "$DB_PASS"`, envOf(fishCmd.Environment), asIs)
		out, err := exec.Command(fish, "-c", script).Output()
		require.NoError(t, err)
		assert.Equal(t, secret, string(out))
	})
}

func TestCmd_renderSkipsExports(t *testing.T) {
	cmd := &Cmd{Script: "echo {T} # {T}", Wait: WaitInternal{Command: "echo {T}"}, Condition: "! echo {T}",
		Secrets: map[string]string{"S": "{T}"}, Options: CmdOptions{Secrets: []string{"S"}}}
	env := []string{`E="it's # {T}"`}
	render := func(s string) string { return strings.ReplaceAll(s, "{T}", "it's # export X=1") }
	want := `/bin/sh -c 'export E="it'\''s # {T}"; export S="{T}"; echo it'\''s # export X=1'`

	command, rdr := cmd.GetScript(env, render)
	assert.Nil(t, rdr)
	assert.Equal(t, want, command)

	command, rdr = cmd.GetWait(env, render)
	assert.Nil(t, rdr)
	assert.Equal(t, want, command)

	command, rdr, inverted := cmd.GetCondition(env, render)
	assert.Nil(t, rdr)
	assert.Equal(t, want, command)
	assert.True(t, inverted)

	script, err := io.ReadAll(cmd.scriptFile("export A_{T}=1\necho {T}", []string{"R_{T}"}, env, render))
	require.NoError(t, err)
	assert.Equal(t, `#!/bin/sh
set -e
export E="it's # {T}"
export S="{T}"
export A_it's # export X=1=1
echo it's # export X=1

(exit "$?") || exit "$?"
echo setvar A_it's # export X=1=${A_it's # export X=1}
echo setvar R_it's # export X=1=${R_it's # export X=1}
`, string(script))
}

func TestCmd_scriptCommandComments(t *testing.T) {
	tbl := []struct {
		name   string
		script string
		expect string
	}{
		{"trailing comment stripped", "echo hi # a greeting", `/bin/sh -c 'echo hi'`},
		{"param expansion preserved", "echo ${VAR#prefix}", `/bin/sh -c 'echo ${VAR#prefix}'`},
		{"double-quoted hash kept in token", `git commit -m "fix #1"`, `/bin/sh -c 'git commit -m "fix #1"'`},
		{"single-quoted hash kept in assembled string", `echo 'a # b'`, `/bin/sh -c 'echo '\''a # b'\'''`},
		{"mid-token hash preserved", "printf a#b", `/bin/sh -c 'printf a#b'`},
		{"one character", "w", `/bin/sh -c 'w'`},
		{"one character with a comment", " w # who", `/bin/sh -c 'w'`},
	}
	cmd := &Cmd{}
	for _, tc := range tbl {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expect, cmd.scriptCommand(tc.script, envOf(cmd.Environment), asIs))
		})
	}
}

func TestCmd_stripTrailingComment(t *testing.T) {
	tbl := []struct{ in, want string }{
		{`printf %s "build \"candidate #42\""`, `printf %s "build \"candidate #42\""`},
		{`echo 'don'\''t close #12'`, `echo 'don'\''t close #12'`},
		{`echo a\ #42`, `echo a\ #42`},
		{`echo \" # c "`, `echo \" `},
		{`echo a\\ # c`, `echo a\\ `},
		{`echo "a\\" # c`, `echo "a\\" `},
		{`echo 'a\' # c`, `echo 'a\' `},
		{`echo a	# c`, `echo a	`},
		{`echo "a # b" 'c # d' e#f # g`, `echo "a # b" 'c # d' e#f `},
		{`echo a\`, `echo a\`},
		{`printf "%s\n" "$(printf "build \"candidate #42\"")" # c`, `printf "%s\n" "$(printf "build \"candidate #42\"")" `},
		{`V="$(printf %s "fix #5 done")"; echo "$V" # c`, `V="$(printf %s "fix #5 done")"; echo "$V" `},
		{"echo \"`echo \"a # b\"`\" # c", "echo \"`echo \"a # b\"`\" "},
		{`L="a #b"; echo ${L% #*} # c`, `L="a #b"; echo ${L% #*} `},
		{`echo "${L:-"a # b"}" # c`, `echo "${L:-"a # b"}" `},
		{`echo "${L:-don't}" # c`, `echo "${L:-don't}" `},
		{`echo "${L:-${M:-don't (x #y}}" # c`, `echo "${L:-${M:-don't (x #y}}" `},
		{`echo ${L:-(x} # c`, `echo ${L:-(x} `},
		{`echo ${L:-'} #x'} # c`, `echo ${L:-'} #x'} `},
		{`echo $'don\'t close #5' # c`, `echo $'don\'t close #5' `},
		{`echo "cost $'5" # c`, `echo "cost $'5" `},
		{`echo $(( (1 + 2) * 3 )) # c`, `echo $(( (1 + 2) * 3 )) `},
		{`(echo "a # b") # c`, `(echo "a # b") `},
		{`echo hi # on ${HOST} "$(x`, `echo hi `},
		{`echo "$(echo a # b`, `echo "$(echo a # b`},
		{`echo 'a # b`, `echo 'a # b`},
		{`# c`, `# c`},
	}
	for _, tt := range tbl {
		t.Run(tt.in, func(t *testing.T) {
			assert.Equal(t, tt.want, (&Cmd{}).stripTrailingComment(tt.in))
		})
	}
}

func TestCmd_commentIsNotRendered(t *testing.T) {
	cmd := &Cmd{Script: `echo ${A} "$(echo "b # c")" # on {HOSTS}`}
	script, _ := cmd.GetScript(envOf(cmd.Environment), func(s string) string { return strings.ReplaceAll(s, "{HOSTS}", "h1\necho unexpected") })
	assert.Equal(t, `/bin/sh -c 'echo ${A} "$(echo "b # c")"'`, script)
}

func TestCmd_oneCharacterCommand(t *testing.T) {
	cmd := &Cmd{Script: "w", Wait: WaitInternal{Command: "w"}, Condition: "!w"}
	script, _ := cmd.GetScript(envOf(cmd.Environment), asIs)
	wait, _ := cmd.GetWait(envOf(cmd.Environment), asIs)
	cond, _, inverted := cmd.GetCondition(envOf(cmd.Environment), asIs)
	assert.Equal(t, []string{"/bin/sh -c 'w'", "/bin/sh -c 'w'", "/bin/sh -c 'w'"}, []string{script, wait, cond})
	assert.True(t, inverted)
}

func TestCmd_getScriptCommandCustomShell(t *testing.T) {
	c, err := New("testdata/f1.yml", &Overrides{SSHShell: "/bin/bash"}, nil)
	require.NoError(t, err)
	t.Logf("%+v", c)
	assert.Len(t, c.Tasks, 1, "single task")

	t.Run("script", func(t *testing.T) {
		cmd := c.Tasks[0].Commands[3]
		assert.Equal(t, "git", cmd.Name, "name")
		res, rdr := cmd.GetScript(envOf(cmd.Environment), asIs)
		assert.Empty(t, res)
		script, err := io.ReadAll(rdr)
		require.NoError(t, err)
		assert.Equal(t, `#!/bin/bash
set -e
git clone https://example.com/remark42.git /srv || true # clone if doesn't exists, but don't fail if exists
cd /srv
git pull

`, string(script))
	})

	t.Run("no-script", func(t *testing.T) {
		cmd := c.Tasks[0].Commands[1]
		assert.Equal(t, "copy configuration", cmd.Name)
		res := cmd.scriptCommand(cmd.Script, envOf(cmd.Environment), asIs)
		assert.Empty(t, res)
	})

	t.Run("script with env", func(t *testing.T) {
		cmd := c.Tasks[0].Commands[4]
		assert.Equal(t, "docker", cmd.Name)
		res, rdr := cmd.GetScript(envOf(cmd.Environment), asIs)
		assert.Empty(t, res)
		script, err := io.ReadAll(rdr)
		require.NoError(t, err)
		assert.Equal(t, `#!/bin/bash
set -e
export BAR="qux"
export FOO="bar"
docker pull umputun/remark42:latest
docker stop remark42 || true
docker rm remark42 || true
docker run -d --name remark42 -p 8080:8080 umputun/remark42:latest

`, string(script))
	})
}

func TestCmd_scriptFileShellInVariable(t *testing.T) {
	tbl := []struct{ name, val, script, want string }{
		{name: "path", val: "/bin/bash", script: "true", want: "#!/bin/bash\nset -e\ntrue\n"},
		{name: "path with an option", val: "/bin/bash -u", script: "true", want: "#!/bin/bash -u\nset -e\ntrue\n"},
		{name: "name", val: "bash", script: "true", want: "#!/usr/bin/env bash\nset -e\ntrue\n"},
		{name: "name with an option", val: "bash -u", script: "true", want: "#!bash -u\nset -e\ntrue\n"},
		{name: "name with a version", val: "bash-5.2", script: "true", want: "#!/usr/bin/env bash-5.2\nset -e\ntrue\n"},
		{name: "name with spaces around", val: " bash ", script: "true", want: "#!/usr/bin/env bash\nset -e\ntrue\n"},
		{name: "no env for an empty value", val: "", script: "true", want: "#!\nset -e\ntrue\n"},
		{name: "no env for an option without a name", val: " -u", script: "true", want: "#! -u\nset -e\ntrue\n"},
		{name: "no env for an assignment", val: "A=B", script: "true", want: "#!A=B\nset -e\ntrue\n"},
		{name: "filled in once", val: "/opt/{SH}/bash", script: "true", want: "#!/opt/{SH}/bash\nset -e\ntrue\n"},
		{name: "in the script's shebang", val: "/bin/bash -e", script: "#!{SH}\ntrue", want: "#!/bin/bash -e\nset -e\ntrue\n"},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			cmd := &Cmd{SSHShell: "{SH}"}
			render := func(s string) string { return strings.ReplaceAll(s, "{SH}", tt.val) }
			script, err := io.ReadAll(cmd.scriptFile(tt.script, nil, nil, render))
			require.NoError(t, err)
			assert.Equal(t, tt.want, string(script))
		})
	}
}

func TestCmd_getScriptFile(t *testing.T) {
	tests := []struct {
		name     string
		cmd      *Cmd
		expected string
	}{
		{
			name: "no environment variables",
			cmd: &Cmd{
				Script: "echo 'Hello, World!'",
			},
			expected: "#!/bin/sh\nset -e\necho 'Hello, World!'\n",
		},
		{
			name: "with custom shebang",
			cmd: &Cmd{
				Script: "#!/bin/bash\necho 'Hello, World!'",
			},
			expected: "#!/bin/bash\nset -e\necho 'Hello, World!'\n",
		},
		{
			name: "with indented shebang",
			cmd: &Cmd{
				Script: "  #!/bin/bash\necho 'Hello, World!'",
			},
			expected: "#!/bin/sh\nset -e\n  #!/bin/bash\necho 'Hello, World!'\n",
		},
		{
			name: "with custom shebang, environment and secrets",
			cmd: &Cmd{
				Script:      "#!/bin/bash\necho 'Hello, World!'",
				Environment: map[string]string{"VAR1": "value1"},
				Secrets:     map[string]string{"SEC1": "secret1"},
				Options:     CmdOptions{Secrets: []string{"SEC1"}},
			},
			expected: "#!/bin/bash\nexport VAR1=\"value1\"\nexport SEC1=\"secret1\"\nset -e\necho 'Hello, World!'\n",
		},
		{
			name: "with non-default shell",
			cmd: &Cmd{
				Script:   "echo 'Hello, World!'",
				SSHShell: "/bin/zsh",
			},
			expected: "#!/bin/zsh\nset -e\necho 'Hello, World!'\n",
		},
		{
			name: "with a shell name",
			cmd: &Cmd{
				Script:   "echo 'Hello, World!'",
				SSHShell: "zsh",
			},
			expected: "#!/usr/bin/env zsh\nset -e\necho 'Hello, World!'\n",
		},
		{
			name: "with a shell name and an option",
			cmd: &Cmd{
				Script:   "echo 'Hello, World!'",
				SSHShell: "zsh -f",
			},
			expected: "#!zsh -f\nset -e\necho 'Hello, World!'\n",
		},
		{
			name: "with one environment variable",
			cmd: &Cmd{
				Script: "echo 'Hello, World!'",
				Environment: map[string]string{
					"VAR1": "value1",
				},
			},
			expected: "#!/bin/sh\nset -e\nexport VAR1=\"value1\"\necho 'Hello, World!'\n",
		},
		{
			name: "with multiple environment variables",
			cmd: &Cmd{
				Script: "echo 'Hello, World!'",
				Environment: map[string]string{
					"VAR1": "value1",
					"VAR2": "value2",
				},
			},
			expected: "#!/bin/sh\nset -e\nexport VAR1=\"value1\"\nexport VAR2=\"value2\"\necho 'Hello, World!'\n",
		},
		{
			name: "with multiple environment variables and secrets",
			cmd: &Cmd{
				Script: "echo 'Hello, World!'",
				Environment: map[string]string{
					"VAR1": "value1",
					"VAR2": "value2",
				},
				Secrets: map[string]string{
					"SEC1": "secret1",
				},
				Options: CmdOptions{
					Secrets: []string{"SEC1"},
				},
			},
			expected: "#!/bin/sh\nset -e\nexport VAR1=\"value1\"\nexport VAR2=\"value2\"\nexport SEC1=\"secret1\"\necho 'Hello, World!'\n",
		},
		{
			name: "with multiple secrets",
			cmd: &Cmd{
				Script: "echo 'Hello, World!'",
				Secrets: map[string]string{
					"SEC1": "secret1",
					"SEC2": "secret2",
					"SEC3": "secret3",
				},
				Options: CmdOptions{
					Secrets: []string{"SEC1", "SEC2"},
				},
			},
			expected: "#!/bin/sh\nset -e\nexport SEC1=\"secret1\"\nexport SEC2=\"secret2\"\necho 'Hello, World!'\n",
		},
		{
			name: "with exports",
			cmd: &Cmd{
				Script: "echo 'Hello, World!'\nexport var1=blah\n export var2=baz",
			},
			expected: "#!/bin/sh\nset -e\necho 'Hello, World!'\nexport var1=blah\n export var2=baz\n\n(exit \"$?\") || exit \"$?\"\necho setvar var1=${var1}\necho setvar var2=${var2}\n",
		},
		{
			name: "with exports and register",
			cmd: &Cmd{
				Script:   "echo 'Hello, World!'\nexport var1=blah\n export var2=baz",
				Register: []string{"var21", "var22", "var23"},
			},
			expected: "#!/bin/sh\nset -e\necho 'Hello, World!'\nexport var1=blah\n export var2=baz\n\n(exit \"$?\") || exit \"$?\"\necho setvar var1=${var1}\necho setvar var2=${var2}\necho setvar var21=${var21}\necho setvar var22=${var22}\necho setvar var23=${var23}\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reader := tt.cmd.scriptFile(tt.cmd.Script, tt.cmd.Register, envOf(tt.cmd.Environment), asIs)
			scriptContentBytes, err := io.ReadAll(reader)
			require.NoError(t, err)
			scriptContent := string(scriptContentBytes)
			assert.Equal(t, tt.expected, scriptContent)
		})
	}
}

func TestCmd_ExportedNames(t *testing.T) {
	tbl := []struct {
		name, script string
		expected     []string
	}{
		{name: "empty"},
		{name: "no exports", script: "echo hello\ncat /tmp/exports.log"},
		{name: "single line", script: "export FOO=bar", expected: []string{"FOO"}},
		{name: "several with indent and quotes", script: "echo 1\n  export FOO='bar'\nexport BAR=\"x=y\"", expected: []string{"FOO", "BAR"}},
		{name: "after shebang", script: "#!/bin/bash\nexport FOO=bar", expected: []string{"FOO"}},
		{name: "templated name", script: "export VER_{SPOT_REMOTE_NAME}=1", expected: []string{"VER_{SPOT_REMOTE_NAME}"}},
		{name: "value only for the second name", script: "export FOO BAR=1\nexport BAZ=2", expected: []string{"BAZ"}},
		{name: "name that starts with export", script: "exportDir=/x\nexport DIR=/y", expected: []string{"DIR"}},
		{name: "quoted name", script: "export \"FOO=1\"\nexport 'BAR'=2\nexport \"$k=$v\"\nexport \\BAZ=3\nexport QUX=4", expected: []string{"QUX"}},
		{name: "variable in the name", script: "export CONFIG_$ENV_TYPE=1", expected: []string{"CONFIG_$ENV_TYPE"}},
		{name: "option before the name", script: "export -- FOO=1\nexport\tBAR=2", expected: []string{"BAR"}},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			cmd := Cmd{Script: tt.script}
			assert.Equal(t, tt.expected, cmd.ExportedNames())
		})
	}
}

func TestCmd_UnmarshalYAML(t *testing.T) {
	type testCase struct {
		name        string
		yamlInput   string
		expectedCmd Cmd
		expectedErr bool
	}

	testCases := []testCase{
		{
			name: "simple case",
			yamlInput: `
name: test
script: echo "Hello, World!"
`,
			expectedCmd: Cmd{
				Name:   "test",
				Script: `echo "Hello, World!"`,
			},
		},

		{
			name: "delete multiple sets",
			yamlInput: `
name: test
delete:
  - {path: source1}
  - {path: source2}
`,
			expectedCmd: Cmd{
				Name:    "test",
				MDelete: []DeleteInternal{{Location: "source1"}, {Location: "source2"}},
			},
		},
		{
			name: "simple copy",
			yamlInput: `
name: test
copy: {src: source, dst: destination}
`,
			expectedCmd: Cmd{
				Name: "test",
				Copy: CopyInternal{Source: "source", Dest: "destination", Direction: "push"},
			},
		},
		{
			name: "copy multiple sets",
			yamlInput: `
name: test
copy:
  - {src: source1, dst: destination1}
  - {src: source2, dst: destination2}
`,
			expectedCmd: Cmd{
				Name:  "test",
				MCopy: []CopyInternal{{Source: "source1", Dest: "destination1", Direction: "push"}, {Source: "source2", Dest: "destination2", Direction: "push"}},
			},
		},

		{
			name: "simple sync",
			yamlInput: `
name: sync dirs
sync: {src: ".", dst: "/srv", exclude: [".DS_Store", ".git", ".idea", ".gitignore", "var", "spot.yml"]}
`,
			expectedCmd: Cmd{
				Name: "sync dirs",
				Sync: SyncInternal{Source: ".", Dest: "/srv", Exclude: []string{".DS_Store", ".git", ".idea", ".gitignore", "var", "spot.yml"}},
			},
		},
		{
			name: "msync",
			yamlInput: `
name: test
sync:
  - {src: source1, dst: destination1}
  - {src: source2, dst: destination2}
`,
			expectedCmd: Cmd{
				Name:  "test",
				MSync: []SyncInternal{{Source: "source1", Dest: "destination1"}, {Source: "source2", Dest: "destination2"}},
			},
		},

		{
			name: "All fields",
			yamlInput: `
name: test
copy:
  src: source
  dst: destination
mcopy:
  - src: source1
    dst: destination1
  - src: source2
    dst: destination2
sync:
  src: sync-source
  dst: sync-destination
delete:
  path: path-to-delete
wait:
  interval: 5s
  timeout: 1m
  cmd: echo "waiting"
script: echo "Hello, World!"
env:
  KEY: VALUE
options:
  ignore_errors: true
  no_auto: true
  local: true
  secrets: [s1, s2]
`,
			expectedCmd: Cmd{
				Name:   "test",
				Script: `echo "Hello, World!"`,
				Copy: CopyInternal{
					Source:    "source",
					Dest:      "destination",
					Direction: "push",
				},
				MCopy: []CopyInternal{
					{
						Source:    "source1",
						Dest:      "destination1",
						Direction: "push",
					},
					{
						Source:    "source2",
						Dest:      "destination2",
						Direction: "push",
					},
				},
				Sync: SyncInternal{
					Source: "sync-source",
					Dest:   "sync-destination",
				},
				Delete: DeleteInternal{
					Location: "path-to-delete",
				},
				Wait: WaitInternal{
					CheckDuration: time.Second * 5,
					Timeout:       time.Minute,
					Command:       `echo "waiting"`,
				},
				Environment: map[string]string{
					"KEY": "VALUE",
				},
				Options: CmdOptions{
					IgnoreErrors: true,
					NoAuto:       true,
					Local:        true,
					Secrets:      []string{"s1", "s2"},
				},
			},
		},
		{
			name: "copy with pull direction",
			yamlInput: `
name: download file
copy: {src: /remote/file.txt, dst: ./local/, direction: pull}
`,
			expectedCmd: Cmd{
				Name: "download file",
				Copy: CopyInternal{Source: "/remote/file.txt", Dest: "./local/", Direction: "pull"},
			},
		},
		{
			name: "copy with explicit push direction",
			yamlInput: `
name: upload file
copy: {src: ./local/file.txt, dst: /remote/, direction: push}
`,
			expectedCmd: Cmd{
				Name: "upload file",
				Copy: CopyInternal{Source: "./local/file.txt", Dest: "/remote/", Direction: "push"},
			},
		},
		{
			name: "multiple copy with mixed directions",
			yamlInput: `
name: mixed copy
copy:
  - {src: /remote/config.yml, dst: ./backup/, direction: pull}
  - {src: ./new-config.yml, dst: /remote/, direction: push}
  - {src: /remote/data.csv, dst: ./data/, direction: pull}
`,
			expectedCmd: Cmd{
				Name: "mixed copy",
				MCopy: []CopyInternal{
					{Source: "/remote/config.yml", Dest: "./backup/", Direction: "pull"},
					{Source: "./new-config.yml", Dest: "/remote/", Direction: "push"},
					{Source: "/remote/data.csv", Dest: "./data/", Direction: "pull"},
				},
			},
		},
		{
			name: "copy without direction defaults to push",
			yamlInput: `
name: default push
copy: {src: ./file.txt, dst: /remote/}
`,
			expectedCmd: Cmd{
				Name: "default push",
				Copy: CopyInternal{Source: "./file.txt", Dest: "/remote/", Direction: "push"},
			},
		},
		{
			name: "multiple copy without direction defaults to push",
			yamlInput: `
name: default push multi
copy:
  - {src: ./file1.txt, dst: /remote/}
  - {src: ./file2.txt, dst: /remote/}
`,
			expectedCmd: Cmd{
				Name: "default push multi",
				MCopy: []CopyInternal{
					{Source: "./file1.txt", Dest: "/remote/", Direction: "push"},
					{Source: "./file2.txt", Dest: "/remote/", Direction: "push"},
				},
			},
		},
		{
			name: "invalid direction value",
			yamlInput: `
name: invalid direction
copy: {src: ./file.txt, dst: /remote/, direction: invalid}
`,
			expectedErr: true,
		},
		{
			name: "invalid direction in mcopy",
			yamlInput: `
name: invalid mcopy direction
copy:
  - {src: ./file1.txt, dst: /remote/, direction: push}
  - {src: ./file2.txt, dst: /remote/, direction: wrong}
`,
			expectedErr: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var c Cmd
			err := yaml.Unmarshal([]byte(tc.yamlInput), &c)

			if tc.expectedErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tc.expectedCmd, c)
			}
		})
	}
}

func TestCmd_yamlRoundTrip(t *testing.T) {
	tbl := []struct {
		name string
		cmd  Cmd
	}{
		{"script", Cmd{Name: "c1", Script: "ls"}},
		{"secrets_file", Cmd{Name: "c1", SecretsFile: &SecretsFileInternal{Dest: "/srv/.env", Vars: []SecretsFileVar{{Name: "A", Key: "k"}}}}},
		{"secrets_file with format", Cmd{Name: "c1", SecretsFile: &SecretsFileInternal{Dest: "/srv/.env", Format: "shell",
			Vars: []SecretsFileVar{{Name: "A", Key: "k"}}}}},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			data, err := yaml.Marshal(tt.cmd)
			require.NoError(t, err)
			var res Cmd
			require.NoError(t, yaml.Unmarshal(data, &res))
			require.NoError(t, res.validate())
			assert.Equal(t, tt.cmd.Script, res.Script)
			assert.Equal(t, tt.cmd.SecretsFile, res.SecretsFile)
		})
	}

	t.Run("default secrets_file format omitted", func(t *testing.T) {
		data, err := yaml.Marshal(Cmd{SecretsFile: &SecretsFileInternal{Dest: "/srv/.env"}})
		require.NoError(t, err)
		assert.Contains(t, string(data), "dst: /srv/.env")
		assert.NotContains(t, string(data), "format:")
	})
}

func TestCmd_validate(t *testing.T) {
	validFile := &SecretsFileInternal{Dest: "/srv/app/.env", Vars: []SecretsFileVar{{Name: "A", Key: "k"}}}
	tbl := []struct {
		name        string
		cmd         Cmd
		expectedErr string
	}{
		{"only script", Cmd{Script: "example_script"}, ""},
		{"only copy", Cmd{Copy: CopyInternal{Source: "source", Dest: "dest"}}, ""},
		{"only mcopy", Cmd{MCopy: []CopyInternal{{Source: "source1", Dest: "dest1"}, {Source: "source2", Dest: "dest2"}}}, ""},
		{"only delete", Cmd{Delete: DeleteInternal{Location: "location"}}, ""},
		{"only sync", Cmd{Sync: SyncInternal{Source: "source", Dest: "dest"}}, ""},
		{"only msync", Cmd{MSync: []SyncInternal{{Source: "source", Dest: "dest"}}}, ""},
		{"only wait", Cmd{Wait: WaitInternal{Command: "command"}}, ""},
		{"only line", Cmd{Line: LineInternal{File: "/etc/bashrc", Match: "^PS1=", Delete: true}}, ""},
		{"line without operation", Cmd{Line: LineInternal{File: "/etc/bashrc", Match: "^PS1="}},
			"one of [script, copy, mcopy, delete, mdelete, sync, msync, wait, line, echo, secrets_file] must be set"},
		{"multiple fields set", Cmd{Script: "example_script", Copy: CopyInternal{Source: "source", Dest: "dest"}},
			"only one of [script, copy] is allowed"},
		{"nothing set", Cmd{}, "one of [script, copy, mcopy, delete, mdelete, sync, msync, wait, line, echo, secrets_file] must be set"},
		{"only secrets_file", Cmd{SecretsFile: validFile}, ""},
		{"secrets_file with script", Cmd{Script: "example_script", SecretsFile: validFile}, "only one of [script, secrets_file] is allowed"},
		{"incomplete secrets_file with script", Cmd{Script: "example_script", SecretsFile: &SecretsFileInternal{}},
			"only one of [script, secrets_file] is allowed"},
		{"secrets_file with register", Cmd{SecretsFile: validFile, Register: []string{"a"}},
			"register is only allowed with script command"},
		{"script with register", Cmd{Script: "example_script", Register: []string{"a", "b"}}, ""},
		{"unexpected register", Cmd{Copy: CopyInternal{Source: "source", Dest: "dest"}, Register: []string{"a", "b"}},
			"register is only allowed with script command"},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.cmd.validate()
			if tt.expectedErr != "" {
				assert.EqualError(t, err, tt.expectedErr)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestCmd_validateSecretsFile(t *testing.T) {
	badDst := func(dst string) string {
		return fmt.Sprintf("secrets_file dst %q is not a clean absolute path without variables", dst)
	}
	ok := []SecretsFileVar{{Name: "A", Key: "k"}}
	tbl := []struct {
		name string
		dst  string
		vars []SecretsFileVar
		err  string
	}{
		{"valid", "/srv/app/.env", ok, ""},
		{"spaces in dst", "/srv/my app/.env", ok, ""},
		{"several vars", "/f", []SecretsFileVar{{Name: "A", Key: "k"}, {Name: "_b2", Key: "k", Field: "f"}}, ""},
		{"no dst", "", ok, badDst("")},
		{"relative dst", "srv/.env", ok, badDst("srv/.env")},
		{"home dst", "~/.env", ok, badDst("~/.env")},
		{"dots in dst", "/srv/../.env", ok, badDst("/srv/../.env")},
		{"trailing slash", "/srv/app/", ok, badDst("/srv/app/")},
		{"double slash", "/srv//app", ok, badDst("/srv//app")},
		{"dollar in dst", "/srv/$APP/.env", ok, badDst("/srv/$APP/.env")},
		{"braces in dst", "/srv/{SPOT_REMOTE_NAME}/.env", ok, badDst("/srv/{SPOT_REMOTE_NAME}/.env")},
		{"no vars", "/f", nil, "secrets_file has no vars"},
		{"no name", "/f", []SecretsFileVar{{Key: "k"}}, `secrets_file variable name "" is invalid`},
		{"bad name", "/f", []SecretsFileVar{{Name: "A-B", Key: "k"}}, `secrets_file variable name "A-B" is invalid`},
		{"name with newline", "/f", []SecretsFileVar{{Name: "A\n", Key: "k"}}, `secrets_file variable name "A\n" is invalid`},
		{"name starts with digit", "/f", []SecretsFileVar{{Name: "1A", Key: "k"}}, `secrets_file variable name "1A" is invalid`},
		{"duplicated name", "/f", []SecretsFileVar{{Name: "A", Key: "k"}, {Name: "A", Key: "k2"}},
			`secrets_file variable "A" is duplicated`},
		{"no key", "/f", []SecretsFileVar{{Name: "A"}}, `secrets_file variable "A" has no key`},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			err := (&Cmd{SecretsFile: &SecretsFileInternal{Dest: tt.dst, Vars: tt.vars}}).validate()
			if tt.err != "" {
				require.EqualError(t, err, tt.err)
				return
			}
			require.NoError(t, err)
		})
	}

	for _, format := range []string{"", "plain", "compose", "shell"} {
		t.Run("valid format "+format, func(t *testing.T) {
			require.NoError(t, (&Cmd{SecretsFile: &SecretsFileInternal{Dest: "/f", Format: format, Vars: ok}}).validate())
		})
	}
	for _, format := range []string{"dotenv", "Plain", " plain", "plain "} {
		t.Run("invalid format "+format, func(t *testing.T) {
			err := (&Cmd{SecretsFile: &SecretsFileInternal{Dest: "/f", Format: format, Vars: ok}}).validate()
			require.EqualError(t, err, fmt.Sprintf("secrets_file format %q is invalid, must be 'plain', 'compose' or 'shell'", format))
		})
	}
}

func TestCmd_GetWait(t *testing.T) {
	testCases := []struct {
		name           string
		cmd            *Cmd
		expectedCmd    string
		expectedReader io.Reader
	}{
		{
			name: "single-line wait command",
			cmd: &Cmd{
				Wait: WaitInternal{
					Timeout: time.Second * 10,
					Command: "echo Hello, World!",
				},
			},
			expectedCmd: `/bin/sh -c 'echo Hello, World!'`,
		},
		{
			name: "multi-line wait command",
			cmd: &Cmd{
				Wait: WaitInternal{
					Timeout: time.Second * 20,
					Command: `echo 'Hello, World!'
echo 'Goodbye, World!'`,
				},
			},
			expectedReader: strings.NewReader(`#!/bin/sh
set -e
echo 'Hello, World!'
echo 'Goodbye, World!'
`),
		},
		{
			name:           "multi-line wait command with export",
			cmd:            &Cmd{Wait: WaitInternal{Command: "export A=1\ntest -f /tmp/$A"}},
			expectedReader: strings.NewReader("#!/bin/sh\nset -e\nexport A=1\ntest -f /tmp/$A\n"),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			cmd, reader := tc.cmd.GetWait(envOf(tc.cmd.Environment), asIs)
			assert.Equal(t, tc.expectedCmd, cmd)

			if tc.expectedReader != nil {
				expectedBytes, err := io.ReadAll(tc.expectedReader)
				require.NoError(t, err)

				actualBytes, err := io.ReadAll(reader)
				require.NoError(t, err)

				assert.Equal(t, string(expectedBytes), string(actualBytes))
			} else {
				assert.Nil(t, reader)
			}
		})
	}
}

func TestCmd_GetCondition(t *testing.T) {
	testCases := []struct {
		name           string
		cmd            *Cmd
		expectedCmd    string
		expectedReader io.Reader
		expectedInvert bool
	}{
		{
			name:           "single-line wait command",
			cmd:            &Cmd{Condition: "echo Hello, World!"},
			expectedCmd:    `/bin/sh -c 'echo Hello, World!'`,
			expectedInvert: false,
		},
		{
			name:           "single-line wait command inverted",
			cmd:            &Cmd{Condition: "! echo Hello, World!"},
			expectedCmd:    `/bin/sh -c 'echo Hello, World!'`,
			expectedInvert: true,
		},
		{
			name: "multi-line wait command",
			cmd: &Cmd{Condition: `echo 'Hello, World!'
echo 'Goodbye, World!'`,
			},
			expectedReader: strings.NewReader(`#!/bin/sh
set -e
echo 'Hello, World!'
echo 'Goodbye, World!'
`),
			expectedInvert: false,
		},
		{
			name: "multi-line wait command inverted",
			cmd: &Cmd{Condition: `!echo 'Hello, World!'
echo 'Goodbye, World!'`,
			},
			expectedReader: strings.NewReader(`#!/bin/sh
set -e
echo 'Hello, World!'
echo 'Goodbye, World!'
`),
			expectedInvert: true,
		},
		{
			name:           "multi-line condition with export",
			cmd:            &Cmd{Condition: "export A=1\ntest -f /tmp/$A"},
			expectedReader: strings.NewReader("#!/bin/sh\nset -e\nexport A=1\ntest -f /tmp/$A\n"),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			cmd, reader, invert := tc.cmd.GetCondition(envOf(tc.cmd.Environment), asIs)
			assert.Equal(t, tc.expectedCmd, cmd)
			assert.Equal(t, tc.expectedInvert, invert)

			if tc.expectedReader != nil {
				expectedBytes, err := io.ReadAll(tc.expectedReader)
				require.NoError(t, err)

				actualBytes, err := io.ReadAll(reader)
				require.NoError(t, err)

				assert.Equal(t, string(expectedBytes), string(actualBytes))
			} else {
				assert.Nil(t, reader)
			}
		})
	}
}

func TestHasShebang(t *testing.T) {
	testCases := []struct {
		name string
		inp  string
		exp  bool
	}{
		{"empty string", "", false},
		{"no newline", "test data", false},
		{"newline, no shebang", "test\ndata", false},
		{"newline, shebang not at start", "test\n# data", false},
		{"newline, shebang at start", "#!test\ndata", true},
		{"indented shebang", "  #!/bin/bash\ndata", false},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			cmd := &Cmd{} // assuming Cmd is your type with hasShebang method
			require.Equal(t, tc.exp, cmd.hasShebang(tc.inp))
		})
	}
}

func TestCmd_shell(t *testing.T) {
	t.Run("shell is not set", func(t *testing.T) {
		c := Cmd{}
		assert.Equal(t, "/bin/sh", c.shell())
	})

	t.Run("shell is set", func(t *testing.T) {
		c := Cmd{SSHShell: "/bin/bash"}
		assert.Equal(t, "/bin/bash", c.shell())
	})

	t.Run("shell is not set, local", func(t *testing.T) {
		c := Cmd{Options: CmdOptions{Local: true}}
		exp := "/bin/sh"
		if os.Getenv("SHELL") != "" {
			exp = os.Getenv("SHELL")
		}
		assert.Equal(t, exp, c.shell())
	})

	t.Run("shell is set, local", func(t *testing.T) {
		c := Cmd{LocalShell: "/bin/bash", Options: CmdOptions{Local: true}}
		assert.Equal(t, "/bin/bash", c.shell())
	})
}
