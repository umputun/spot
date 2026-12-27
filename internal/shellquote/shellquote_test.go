package shellquote

import (
	"fmt"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReachesShellUnchanged(t *testing.T) {
	values := []string{`location ~ \.php$ {`, `it's \1`, `$HOME $(id) ${X} "q" \"`, "`id` \\`", `C:\\dir`, `a\'b`, `end\`, "a&b|c\\&"}
	for _, shell := range []string{"sh", "bash", "dash", "zsh", "fish"} {
		t.Run(shell, func(t *testing.T) {
			path, err := exec.LookPath(shell)
			if err != nil {
				t.Skipf("%s is not installed", shell)
			}
			for _, v := range values {
				out, err := exec.Command(path, "-c", fmt.Sprintf("printf %%s '%s'", Single(v))).Output()
				require.NoError(t, err)
				assert.Equal(t, v, string(out))

				out, err = exec.Command(path, "-c", "printf %s \""+Double(v)+"\"").Output()
				require.NoError(t, err)
				assert.Equal(t, v, string(out))

				out, err = exec.Command(path, "-c", fmt.Sprintf("echo old | sed 's|^.*$|%s|'", SedReplacement(v))).Output()
				require.NoError(t, err)
				assert.Equal(t, v, strings.TrimSuffix(string(out), "\n"))
			}
		})
	}
}

func TestUnquote(t *testing.T) {
	for _, v := range []string{"", "plain", "'", `\`, `'a'`, `\a\`, `it's '\'' \\ "$x"`, "'\\'", "a\nb"} {
		got, ok := Unquote("'" + Single(v) + "'")
		assert.True(t, ok, v)
		assert.Equal(t, v, got)
	}

	for _, v := range []string{"", "'", "a", "'a", "a'", `'echo 'a b''`, `'a'"'"'b'`, `'a'\$'b'`, `'a'\''`, `'a\b'`, `'a\b'\''c'`, `'a''b'`, `'a'\`} {
		got, ok := Unquote(v)
		assert.False(t, ok, v)
		assert.Empty(t, got)
	}
}

func TestIsName(t *testing.T) {
	tbl := []struct {
		in   string
		want bool
	}{
		{"DB_PASS", true}, {"_x1", true}, {"a", true}, {"", false}, {"1abc", false},
		{"deploy/sudo-password", false}, {"my-key", false}, {"a.b", false},
		{"a b", false}, {"a$(id)", false}, {"É", false},
	}
	for _, tt := range tbl {
		t.Run(tt.in, func(t *testing.T) {
			assert.Equal(t, tt.want, IsName(tt.in))
		})
	}
}
