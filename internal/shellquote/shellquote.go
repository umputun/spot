// Package shellquote escapes text for the quoted strings of generated shell commands.
package shellquote

import "strings"

var (
	single = strings.NewReplacer(`'`, `'\''`, `\`, `'\\'`)
	double = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`, "`", "\"\\`\"")
	sed    = strings.NewReplacer(`\`, `\\`, "&", `\&`, "|", `\|`)
)

// Single escapes s for use inside a single-quoted shell string. Quotes and backslashes are written
// outside the quotes, as fish treats \\ and \' as escapes even inside them.
func Single(s string) string { return single.Replace(s) }

// Double escapes s for use inside a double-quoted shell string, so "$" and "`" in it are not expanded. A backtick
// closes the quotes and is escaped outside them, as fish keeps a \` inside double quotes literally.
func Double(s string) string { return double.Replace(s) }

// Unquote reads back s written as '<text>' with the text escaped by Single. It reports false for anything else.
func Unquote(s string) (string, bool) {
	rest, opened := strings.CutPrefix(s, "'")
	rest, closed := strings.CutSuffix(rest, "'")
	if !opened || !closed {
		return "", false
	}
	var res strings.Builder
	for {
		before, after, found := strings.Cut(rest, "'")
		if strings.Contains(before, `\`) { // an escaped backslash is always outside the quotes
			return "", false
		}
		res.WriteString(before)
		if !found {
			return res.String(), true
		}
		if len(after) < 3 || (after[:3] != `\''` && after[:3] != `\\'`) {
			return "", false
		}
		res.WriteByte(after[1])
		rest = after[3:]
	}
}

// SedReplacement escapes s for use as the literal replacement of a single-quoted sed 's|...|...|' command.
func SedReplacement(s string) string { return Single(sed.Replace(s)) }

// IsName reports whether s can be used as a shell variable name.
func IsName(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		isLetter := r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
		isDigit := r >= '0' && r <= '9'
		if !isLetter && (i == 0 || !isDigit) {
			return false
		}
	}
	return true
}
