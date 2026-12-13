// Package shellquote escapes text for the single-quoted strings of generated shell commands.
package shellquote

import "strings"

var (
	single = strings.NewReplacer(`'`, `'\''`, `\`, `'\\'`)
	sed    = strings.NewReplacer(`\`, `\\`, "&", `\&`, "|", `\|`)
)

// Single escapes s for use inside a single-quoted shell string. Quotes and backslashes are written
// outside the quotes, as fish treats \\ and \' as escapes even inside them.
func Single(s string) string { return single.Replace(s) }

// SedReplacement escapes s for use as the literal replacement of a single-quoted sed 's|...|...|' command.
func SedReplacement(s string) string { return Single(sed.Replace(s)) }
