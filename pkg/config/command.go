package config

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"os"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/go-pkgz/stringutils"
	"gopkg.in/yaml.v3"

	"github.com/umputun/spot/internal/shellquote"
)

// bareShellRe matches a shell given by name. env must not get only an option or NAME=value: with -u it
// skips the script without an error, with A=B it starts the script again without end
var bareShellRe = regexp.MustCompile(`^\w[\w.+-]*$`)

var fishRe = regexp.MustCompile(`(^|[/!\s])fish(\s|$)`)

// IsFish reports whether a shell or a hashbang runs fish.
func IsFish(shell string) bool { return fishRe.MatchString(shell) }

// Cmd defines a single command. Yaml parsing is custom, because we want to allow "copy" to accept both single and multiple values
type Cmd struct {
	Name        string               `yaml:"name" toml:"name"`
	Copy        CopyInternal         `yaml:"copy" toml:"copy"`
	MCopy       []CopyInternal       `yaml:"mcopy" toml:"mcopy"` // multiple copy commands, implemented internally
	Sync        SyncInternal         `yaml:"sync" toml:"sync"`
	MSync       []SyncInternal       `yaml:"msync" toml:"msync"` // multiple sync commands, implemented internally
	Delete      DeleteInternal       `yaml:"delete" toml:"delete"`
	MDelete     []DeleteInternal     `yaml:"mdelete" toml:"mdelete"` // multiple delete commands, implemented internally
	Wait        WaitInternal         `yaml:"wait" toml:"wait"`
	Line        LineInternal         `yaml:"line" toml:"line"`                           // line manipulation command
	SecretsFile *SecretsFileInternal `yaml:"secrets_file,omitempty" toml:"secrets_file"` // a pointer, to tell an empty block from no block
	Script      string               `yaml:"script" toml:"script,multiline"`
	Echo        string               `yaml:"echo" toml:"echo"`
	Environment map[string]string    `yaml:"env" toml:"env"`
	Options     CmdOptions           `yaml:"options" toml:"options,omitempty"`
	Condition   string               `yaml:"cond" toml:"cond,omitempty"`
	Register    []string             `yaml:"register" toml:"register"` // register variables from command
	OnExit      string               `yaml:"on_exit" toml:"on_exit"`   // script to run on exit

	Secrets    map[string]string `yaml:"-" toml:"-"` // loaded secrets, filled by playbook
	SSHShell   string            `yaml:"-" toml:"-"` // shell to use for ssh commands, filled by playbook
	SSHTempDir string            `yaml:"-" toml:"-"` // temporary directory for ssh commands, filled by playbook
	LocalShell string            `yaml:"-" toml:"-"` // shell to use for local commands, filled by playbooks
	Captured   map[string]bool   `yaml:"-" toml:"-"` // names in Environment with a value from a command's output
}

// SetCaptured adds a variable with a value from a command's output, a name that is set already keeps its value.
func (cmd *Cmd) SetCaptured(name, value string) {
	if _, ok := cmd.Environment[name]; ok {
		return
	}
	if cmd.Environment == nil {
		cmd.Environment = make(map[string]string)
	}
	if cmd.Captured == nil {
		cmd.Captured = make(map[string]bool)
	}
	cmd.Environment[name] = value
	cmd.Captured[name] = true
}

// CmdOptions defines options for a command
type CmdOptions struct {
	IgnoreErrors bool     `yaml:"ignore_errors" toml:"ignore_errors"` // ignore errors and continue
	NoAuto       bool     `yaml:"no_auto" toml:"no_auto"`             // don't run command automatically
	Local        bool     `yaml:"local" toml:"local"`                 // run command on localhost
	Sudo         bool     `yaml:"sudo" toml:"sudo"`                   // run command with sudo
	SudoPassword string   `yaml:"sudo_password" toml:"sudo_password"` // secret key for sudo password
	Secrets      []string `yaml:"secrets" toml:"secrets"`             // list of secrets (keys) to load
	OnlyOn       []string `yaml:"only_on" toml:"only_on"`             // only run on these hosts
}

// CopyInternal defines copy command, implemented internally
type CopyInternal struct {
	Source    string   `yaml:"src" toml:"src"`             // source must be a file or a glob pattern
	Dest      string   `yaml:"dst" toml:"dst"`             // destination must be a file or a directory
	Direction string   `yaml:"direction" toml:"direction"` // "push" (default, upload) or "pull" (download)
	Mkdir     bool     `yaml:"mkdir" toml:"mkdir"`         // create destination directory if it does not exist
	Force     bool     `yaml:"force" toml:"force"`         // force copy even if source and destination are the same
	Exclude   []string `yaml:"exclude" toml:"exclude"`     // exclude files matching these patterns
	ChmodX    bool     `yaml:"chmod+x" toml:"chmod+x"`     // make every copied file executable (push only)
}

// SyncInternal defines sync command (recursive copy), implemented internally
type SyncInternal struct {
	Source  string   `yaml:"src" toml:"src"`         // source must be a directory
	Dest    string   `yaml:"dst" toml:"dst"`         // destination must be a directory
	Delete  bool     `yaml:"delete" toml:"delete"`   // delete files in destination that are not in source
	Exclude []string `yaml:"exclude" toml:"exclude"` // exclude files matching these patterns
}

// DeleteInternal defines delete command, implemented internally
type DeleteInternal struct {
	Location  string   `yaml:"path" toml:"path"`
	Recursive bool     `yaml:"recur" toml:"recur"`
	Exclude   []string `yaml:"exclude" toml:"exclude"`
}

// WaitInternal defines wait command, implemented internally
type WaitInternal struct {
	Timeout       time.Duration `yaml:"timeout" toml:"timeout"`
	CheckDuration time.Duration `yaml:"interval" toml:"interval"`
	Command       string        `yaml:"cmd" toml:"cmd,multiline"`
}

// LineInternal defines line manipulation command, implemented internally
type LineInternal struct {
	File    string `yaml:"file" toml:"file"`       // target file path
	Match   string `yaml:"match" toml:"match"`     // regex pattern to match
	Delete  bool   `yaml:"delete" toml:"delete"`   // delete matching lines
	Replace string `yaml:"replace" toml:"replace"` // replace matching lines with this
	Append  string `yaml:"append" toml:"append"`   // append this line if pattern not found
}

// GetScript returns a script string and an io.Reader based on the command being single line or multiline.
// env has the variables to export as NAME="value", ready for the shell, Environment is not read here.
// render fills in the template variables of the script, neither env nor the secrets go through it.
func (cmd *Cmd) GetScript(env []string, render func(string) string) (command string, rdr io.Reader) {
	if cmd.Script == "" {
		return "", nil
	}

	elems := strings.Split(cmd.Script, "\n")
	// if there are multiple lines, we need to use a script file.
	// export presence should be treated as multiline for env vars to be set. The same thing for register variables.
	if len(elems) > 1 || strings.Contains(cmd.Script, "export") || len(cmd.Register) > 0 {
		log.Printf("[DEBUG] command %q is multiline, using script file", cmd.Name)
		return "", cmd.scriptFile(cmd.Script, cmd.Register, env, render)
	}

	log.Printf("[DEBUG] command %q is single line, using script string", cmd.Name)
	return cmd.scriptCommand(cmd.Script, env, render), nil
}

// GetWait returns a wait command as a string and an io.Reader based on whether the command is a single line or multiline.
// env and render are used as in GetScript.
func (cmd *Cmd) GetWait(env []string, render func(string) string) (command string, rdr io.Reader) {
	if cmd.Wait.Command == "" {
		return "", nil
	}

	elems := strings.Split(cmd.Wait.Command, "\n")
	if len(elems) > 1 {
		log.Printf("[DEBUG] wait command %q is multiline, using script file", cmd.Name)
		head, body := cmd.scriptParts(cmd.Wait.Command, nil, nil, env, render) // nothing reads the variables of a wait
		return "", strings.NewReader(head + body)
	}

	log.Printf("[DEBUG] wait command %q is single line, using command string", cmd.Name)
	return cmd.scriptCommand(cmd.Wait.Command, env, render), nil
}

// GetCondition returns a condition command as a string and an io.Reader based on whether the command is a single line or multiline.
// both are empty for a condition that is blank after render. env and render are used as in GetScript.
func (cmd *Cmd) GetCondition(env []string, render func(string) string) (command string, rdr io.Reader, inverted bool) {
	if cmd.Condition == "" {
		return "", nil, false
	}

	inverted = strings.HasPrefix(cmd.Condition, "!")
	cond := strings.TrimPrefix(cmd.Condition, "!")
	cond = strings.TrimSpace(cond)

	elems := strings.Split(cond, "\n")
	if len(elems) > 1 {
		log.Printf("[DEBUG] condition %q is multiline, using script file", cmd.Name)
		head, body := cmd.scriptParts(cond, nil, nil, env, render) // nothing reads the variables of a condition
		if strings.TrimSpace(body) == "" {
			return "", nil, inverted
		}
		return "", strings.NewReader(head + body), inverted
	}

	log.Printf("[DEBUG] condition %q is single line, using condition string", cmd.Name)
	body := cmd.commandBody(cond, render)
	if strings.TrimSpace(body) == "" {
		return "", nil, inverted
	}
	return cmd.wrapCommand(body, env, render), nil, inverted
}

// scriptCommand makes a command for the shell from a single-line script, with the exports ahead of it.
func (cmd *Cmd) scriptCommand(inp string, env []string, render func(string) string) string {
	if inp == "" {
		return ""
	}
	return cmd.wrapCommand(cmd.commandBody(inp, render), env, render)
}

// commandBody returns a single-line script without its trailing comment and with the variables filled in.
func (cmd *Cmd) commandBody(inp string, render func(string) string) string {
	// the comment goes before render, a "#" in a variable's value is not a comment
	return render(strings.TrimSpace(cmd.stripTrailingComment(strings.TrimSpace(inp))))
}

// wrapCommand makes a command for the shell from a body with the variables filled in already.
func (cmd *Cmd) wrapCommand(script string, env []string, render func(string) string) string {
	var body strings.Builder
	for _, e := range slices.Concat(env, cmd.getSecrets()) {
		body.WriteString("export " + e + "; ")
	}
	body.WriteString(script)
	return fmt.Sprintf("%s -c '%s'", render(cmd.shell()), shellquote.Single(body.String()))
}

// isShellName reports whether s can be used as a shell variable name.
func (cmd *Cmd) isShellName(s string) bool {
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

// stripTrailingComment removes a trailing shell comment from a single line. a '#' starts a comment only
// at the beginning of a word and outside quotes and substitutions, so ${VAR#prefix} and "fix #1" are preserved.
// a line with unbalanced ones is left whole.
// a backslash in single quotes is literal as in sh, so a \' there, which fish allows, is misread.
func (cmd *Cmd) stripTrailingComment(s string) string {
	var closers []byte // what ends each open quote or substitution, the innermost is the last
	var afterSpace bool
	for i := 0; i < len(s); i++ {
		wordStart := afterSpace
		afterSpace = false
		var closer byte
		if len(closers) > 0 {
			closer = closers[len(closers)-1]
		}
		quoted := bytes.HasSuffix(bytes.TrimRight(closers, "}"), []byte{'"'}) // ${...} inside "" is quoted too
		dollar := s[i] == '$' && i+1 < len(s)
		switch ch := s[i]; {
		case ch == '\\':
			i++
		case closer != 0 && ch == closer:
			closers = closers[:len(closers)-1]
		case closer == '\'':
			continue
		case ch == '`':
			closers = append(closers, '`')
		case dollar && s[i+1] == '(':
			closers = append(closers, ')')
			i++
		case dollar && s[i+1] == '{':
			closers = append(closers, '}')
			i++
		case ch == '"':
			closers = append(closers, '"')
		case quoted:
			continue
		case dollar && s[i+1] == '\'': // the only single quotes with escapes, as in $'don\'t'
			closers = append(closers, '\'')
			i++
		case ch == '\'':
			end := strings.IndexByte(s[i+1:], '\'')
			if end < 0 {
				return s
			}
			i += end + 1
		case ch == '(' && closer != '}':
			closers = append(closers, ')')
		case closer != 0:
			continue
		case ch == ' ' || ch == '\t':
			afterSpace = true
		case ch == '#' && wordStart:
			return s[:i]
		}
	}
	return s
}

// scriptFile returns a reader for script file. All the lines in the command used as a script, with hashbang,
// set -e and environment variables.
func (cmd *Cmd) scriptFile(inp string, register, env []string, render func(string) string) (r io.Reader) {
	head, body := cmd.scriptParts(inp, cmd.exports(inp), register, env, render)
	return strings.NewReader(head + body)
}

// scriptParts returns the generated start of a script file and the script's own lines, with the variables filled in.
// the lines that print the variables from exports and register are added to the end.
func (cmd *Cmd) scriptParts(inp string, exports []exportInfo, register, env []string,
	render func(string) string) (start, body string) {
	var head, buf bytes.Buffer          // the exports go between them and are not rendered
	inp = strings.TrimPrefix(inp, "\n") // trim leading newline if present; can be due to multiline yaml format
	lines := strings.Split(inp, "\n")
	// a custom shebang is honored only on the first line, so it goes ahead of the exports
	customShebang := cmd.hasShebang(inp)
	if customShebang {
		head.WriteString(render(lines[0]) + "\n")
		lines = lines[1:]
	}
	if !customShebang {
		shell := render(cmd.shell())
		if name := strings.TrimSpace(shell); bareShellRe.MatchString(name) {
			shell = "/usr/bin/env " + name // a hashbang needs a path, not a bare name
		}
		head.WriteString("#!" + shell + "\n")
		head.WriteString("set -e\n")
	}

	var envs strings.Builder
	for _, e := range slices.Concat(env, cmd.getSecrets()) {
		envs.WriteString(fmt.Sprintf("export %s\n", e))
	}
	if customShebang {
		envs.WriteString("set -e\n") // after the exports, so bash keeps going past an invalid export name
	}

	for _, line := range lines {
		buf.WriteString(line)
		buf.WriteString("\n")
	}

	hashbang, _, _ := strings.Cut(head.String(), "\n")
	if (len(exports) > 0 || len(register) > 0) && !IsFish(hashbang) { // fish can't read $?
		// the echo lines below would replace the status of the last command, so the script ends here if it failed.
		// the blank line is for a script that ends in a backslash, which would join this line to its last command
		buf.WriteString("\n(exit \"$?\") || exit \"$?\"\n")
	}

	// each exported variable is printed as a setvar command to be captured by the caller
	exported := []string{} // collect all exported variables to avoid duplicates in setvar output
	if len(exports) > 0 {
		for _, expInfo := range exports {
			// include SQ marker for single-quoted variables
			if expInfo.singleQuoted {
				buf.WriteString(fmt.Sprintf("echo \"setvar %s:SQ=${%s}\"\n", expInfo.key, expInfo.key))
			} else {
				buf.WriteString(fmt.Sprintf("echo setvar %s=${%s}\n", expInfo.key, expInfo.key))
			}
			exported = append(exported, expInfo.key)
		}
	}

	// each register variable is printed as a setvar command to be captured by the caller
	if len(register) > 0 {
		for _, v := range register {
			if stringutils.Contains(v, exported) {
				// if already exported, we don't need to print it again
				continue
			}
			buf.WriteString(fmt.Sprintf("echo setvar %s=${%s}\n", v, v))
		}
	}

	return head.String() + envs.String(), render(buf.String())
}

type exportInfo struct {
	key          string
	singleQuoted bool
}

// exports returns the variables exported by the script lines, in order of appearance
func (cmd *Cmd) exports(inp string) (res []exportInfo) {
	for line := range strings.SplitSeq(inp, "\n") {
		if key, singleQuoted := cmd.exportKeyWithQuote(line); key != "" {
			res = append(res, exportInfo{key: key, singleQuoted: singleQuoted})
		}
	}
	return res
}

// ExportedNames returns names of the variables exported by the script. Names are not templated.
func (cmd *Cmd) ExportedNames() (res []string) {
	for _, exp := range cmd.exports(cmd.Script) {
		res = append(res, exp.key)
	}
	return res
}

// exportKeyWithQuote returns the export key and whether it was single-quoted
func (cmd *Cmd) exportKeyWithQuote(line string) (key string, singleQuoted bool) {
	expKey, found := strings.CutPrefix(strings.TrimSpace(line), "export")
	if !found || strings.TrimLeft(expKey, " \t") == expKey { // "exportDir=/x" is a plain assignment
		return "", false
	}
	expElems := strings.SplitN(expKey, "=", 2)
	if len(expElems) != 2 {
		return "", false
	}

	key = strings.TrimSpace(expElems[0])
	if strings.ContainsAny(key, " \t\"'\\") { // "export A B=1", an option or a quoted name, "${A B}" would fail the script
		return "", false
	}
	value := strings.TrimSpace(expElems[1])

	// check if value was single-quoted (literal value preserved)
	singleQuoted = strings.HasPrefix(value, "'") && strings.HasSuffix(value, "'")
	return key, singleQuoted
}

func (cmd *Cmd) hasShebang(inp string) bool {
	return strings.HasPrefix(inp, "#!") // the kernel reads a shebang only at byte zero
}

// secretQuoter escapes a value for a double-quoted shell string, so "$" and "`" in a secret are not expanded.
// a backtick closes the quote and is escaped outside it, since fish keeps a \` inside double quotes literally
var secretQuoter = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`, "`", "\"\\`\"")

// getSecrets returns a sorted list of secrets keys from the secrets slice (part of the command).
// a key that is not a shell name is left out: "export a/b=..." stops a script, a bare "a/b=..."
// runs as a command, and a key such as "TOKEN=prod" would export TOKEN.
// sudo reads such keys from cmd.Secrets directly.
func (cmd *Cmd) getSecrets() []string {
	secrets := []string{}
	for _, k := range cmd.Options.Secrets {
		if !cmd.isShellName(k) {
			continue
		}
		if v := cmd.Secrets[k]; v != "" {
			secrets = append(secrets, k+`="`+secretQuoter.Replace(v)+`"`)
		}
	}
	slices.Sort(secrets)
	return secrets
}

// UnmarshalYAML implements yaml.Unmarshaler interface
// It allows to unmarshal a "copy", "sync" and "delete" from a single field or a slice
// All other fields are unmarshalled as usual.
func (cmd *Cmd) UnmarshalYAML(unmarshal func(any) error) error {
	var asMap map[string]any
	if err := unmarshal(&asMap); err != nil {
		return err
	}

	// those fields are special and can be unmarshalled from a single field or a slice
	specialFlds := []struct {
		fld        string
		destSingle any
		destSlice  any
	}{
		{"copy", &cmd.Copy, &cmd.MCopy},
		{"sync", &cmd.Sync, &cmd.MSync},
		{"delete", &cmd.Delete, &cmd.MDelete},
	}

	// helper function to check if a field is special, matching by filed name (yaml tag)
	isSpecialFld := func(fld string) bool {
		for _, sf := range specialFlds {
			if sf.fld == fld {
				return true
			}
		}
		return false
	}

	// helper function to unmarshal a field into a given target
	unmarshalField := func(fieldName string, target any) error {
		fieldValue, exists := asMap[fieldName]
		if !exists {
			return nil
		}

		fieldBytes, err := yaml.Marshal(fieldValue)
		if err != nil {
			return err
		}

		decoder := yaml.NewDecoder(bytes.NewReader(fieldBytes))
		decoder.KnownFields(true)

		err = decoder.Decode(target)
		if err != nil {
			return fmt.Errorf("failed to decode field %q: %w", fieldName, err)
		}

		return nil
	}

	// iterate over all fields in the struct and unmarshal them
	structType := reflect.TypeFor[Cmd]()
	structValue := reflect.ValueOf(cmd).Elem()
	for i := 0; i < structType.NumField(); i++ {
		field := structType.Field(i)
		fieldName, _, _ := strings.Cut(field.Tag.Get("yaml"), ",")

		// skip special fields, fields without yaml tag or with "-"
		if isSpecialFld(fieldName) || fieldName == "" || fieldName == "-" {
			continue
		}

		fieldPtr := structValue.Field(i).Addr().Interface()
		if err := unmarshalField(fieldName, fieldPtr); err != nil {
			return err
		}
	}

	// copy, sync and delete are special cases, as they can be either a struct or a list of structs
	for _, sf := range specialFlds {
		if err := unmarshalField(sf.fld, sf.destSingle); err != nil {
			if err := unmarshalField(sf.fld, sf.destSlice); err != nil {
				return err
			}
		}
	}

	// a bare "secrets_file:" decodes to nil, the same as no command at all
	if _, ok := asMap["secrets_file"]; ok && cmd.SecretsFile == nil {
		cmd.SecretsFile = &SecretsFileInternal{}
	}

	// set defaults and validate copy direction
	if cmd.Copy.Source != "" && cmd.Copy.Dest != "" {
		if cmd.Copy.Direction == "" {
			cmd.Copy.Direction = "push"
		}
		if cmd.Copy.Direction != "push" && cmd.Copy.Direction != "pull" {
			return fmt.Errorf("invalid copy direction %q, must be 'push' or 'pull'", cmd.Copy.Direction)
		}
	}

	// propagate defaults and validate copy direction for multiple copy commands
	for i := range cmd.MCopy {
		if cmd.MCopy[i].Direction == "" {
			cmd.MCopy[i].Direction = "push"
		}
		if cmd.MCopy[i].Direction != "push" && cmd.MCopy[i].Direction != "pull" {
			return fmt.Errorf("invalid copy direction %q in mcopy[%d], must be 'push' or 'pull'", cmd.MCopy[i].Direction, i)
		}
	}

	return nil
}

// validate checks if a Cmd has the exactly one command type set (script, copy, mcopy, delete, sync, wait, line, echo
// or secrets_file) and returns an error if there are either multiple command types set or none set.
func (cmd *Cmd) validate() error {
	cmdTypes := []struct {
		name  string
		check func() bool
	}{
		{"script", func() bool { return cmd.Script != "" }},
		{"copy", func() bool { return cmd.Copy.Source != "" && cmd.Copy.Dest != "" }},
		{"mcopy", func() bool { return len(cmd.MCopy) > 0 }},
		{"delete", func() bool { return cmd.Delete.Location != "" }},
		{"mdelete", func() bool { return len(cmd.MDelete) > 0 }},
		{"sync", func() bool { return cmd.Sync.Source != "" && cmd.Sync.Dest != "" }},
		{"msync", func() bool { return len(cmd.MSync) > 0 }},
		{"wait", func() bool { return cmd.Wait.Command != "" }},
		{"line", func() bool {
			return cmd.Line.File != "" && cmd.Line.Match != "" &&
				(cmd.Line.Delete || cmd.Line.Replace != "" || cmd.Line.Append != "")
		}},
		{"echo", func() bool { return cmd.Echo != "" }},
		{"secrets_file", func() bool { return cmd.SecretsFile != nil }},
	}

	setCmds := make([]string, 0, 2)
	names := make([]string, 0, len(cmdTypes))
	for _, cmdType := range cmdTypes {
		names = append(names, cmdType.name)
		if cmdType.check() {
			setCmds = append(setCmds, cmdType.name)
		}
	}

	if len(setCmds) > 1 {
		return fmt.Errorf("only one of [%s] is allowed", strings.Join(setCmds, ", "))
	}

	if len(setCmds) == 0 {
		return fmt.Errorf("one of [%s] must be set", strings.Join(names, ", "))
	}

	// make sure what register used with script and not with other commands
	if cmd.Script == "" && len(cmd.Register) > 0 {
		return fmt.Errorf("register is only allowed with script command")
	}
	return cmd.validateSecretsFile()
}

func (cmd *Cmd) validateSecretsFile() error {
	sf := cmd.SecretsFile
	if sf == nil {
		return nil
	}
	// dst is never templated, as env carries remote output, so a template variable in it is a mistake
	if !path.IsAbs(sf.Dest) || path.Clean(sf.Dest) != sf.Dest || strings.ContainsAny(sf.Dest, "${}") {
		return fmt.Errorf("secrets_file dst %q is not a clean absolute path without variables", sf.Dest)
	}
	if !slices.Contains([]string{"", "plain", "compose", "shell"}, sf.Format) {
		return fmt.Errorf("secrets_file format %q is invalid, must be 'plain', 'compose' or 'shell'", sf.Format)
	}
	if len(sf.Vars) == 0 {
		return fmt.Errorf("secrets_file has no vars")
	}
	seen := make(map[string]bool, len(sf.Vars))
	for _, v := range sf.Vars {
		if !cmd.isShellName(v.Name) {
			return fmt.Errorf("secrets_file variable name %q is invalid", v.Name)
		}
		if seen[v.Name] {
			return fmt.Errorf("secrets_file variable %q is duplicated", v.Name)
		}
		seen[v.Name] = true
		if v.Key == "" {
			return fmt.Errorf("secrets_file variable %q has no key", v.Name)
		}
	}
	return nil
}

// shell returns the shell to use for multi-line commands.
// If Local is set, it returns LocalShell, otherwise SSHShell.
// If LocalShell is not set, it returns OS default shell and if this one is not set, it returns /bin/sh.
// For SSHShell, it returns /bin/sh if not sets.
func (cmd *Cmd) shell() string {
	if cmd.Options.Local {
		if cmd.LocalShell != "" {
			return cmd.LocalShell
		}
		res := os.Getenv("SHELL")
		if res != "" {
			return res
		}
		return "/bin/sh"
	}

	if cmd.SSHShell == "" {
		return "/bin/sh"
	}
	return cmd.SSHShell
}
