package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hashicorp/go-multierror"
	"github.com/pelletier/go-toml/v2"
	"gopkg.in/yaml.v3"

	"github.com/umputun/spot/internal/shellquote"
	"github.com/umputun/spot/pkg/config/deepcopy"
)

//go:generate moq -out mocks/secrets.go -pkg mocks -skip-ensure -fmt goimports . SecretsProvider

// remote commands use the directory unquoted in a shell and as is in sftp, so it has to mean the same in both
var sshTempDirRe = regexp.MustCompile(`^/[\p{L}\p{M}\p{N}/._+@:-]*$`)

// CheckTempDir returns an error if dir can't be used as a temporary directory of remote commands.
func CheckTempDir(dir string) error {
	if !sshTempDirRe.MatchString(dir) {
		return fmt.Errorf("%q is not an absolute path of letters, digits and : / . _ - + @", dir)
	}
	return nil
}

// PlayBook defines the top-level config object
type PlayBook struct {
	User       string            `yaml:"user" toml:"user"`               // ssh user
	SSHKey     string            `yaml:"ssh_key" toml:"ssh_key"`         // ssh key
	SSHShell   string            `yaml:"ssh_shell" toml:"ssh_shell"`     // ssh shell to use
	SSHTempDir string            `yaml:"ssh_temp" toml:"ssh_temp"`       // ssh temp dir to use
	LocalShell string            `yaml:"local_shell" toml:"local_shell"` // local shell to use
	Inventory  string            `yaml:"inventory" toml:"inventory"`     // inventory file or url
	Targets    map[string]Target `yaml:"targets" toml:"targets"`         // list of targets/environments
	Tasks      []Task            `yaml:"tasks" toml:"tasks"`             // list of tasks

	inventory       *InventoryData    // loaded inventory
	overrides       *Overrides        // overrides passed from cli
	secrets         map[string]string // list of all discovered secrets
	secretsProvider SecretsProvider   // secret's provider to use
	lazySecrets     *lazySecrets
}

// SecretsProvider defines interface for secrets providers.
// Get can be called concurrently for different keys.
type SecretsProvider interface {
	Get(key string) (string, error)
}

// SimplePlayBook defines simplified top-level config
// It is used for unmarshalling only, and result used to make the usual PlayBook
type SimplePlayBook struct {
	User       string     `yaml:"user" toml:"user"`                 // ssh user
	SSHKey     string     `yaml:"ssh_key" toml:"ssh_key"`           // ssh key
	SSHShell   string     `yaml:"ssh_shell" toml:"ssh_shell"`       // ssh shell to uses
	SSHTempDir string     `yaml:"ssh_temp" toml:"ssh_temp"`         // ssh temp dir to use
	LocalShell string     `yaml:"local_shell" toml:"local_shell"`   // local shell to use
	Inventory  string     `yaml:"inventory" toml:"inventory"`       // inventory file or url
	Targets    []string   `yaml:"targets" toml:"targets"`           // list of names
	Target     string     `yaml:"target" toml:"target"`             // a single target to run task on
	Task       []Cmd      `yaml:"task" toml:"task"`                 // single task is a list of commands
	Options    CmdOptions `yaml:"options" toml:"options,omitempty"` // options for all commands
}

// Task defines multiple commands runs together
type Task struct {
	Import   string     `yaml:"import" toml:"import"` // path to external task file to import
	Name     string     `yaml:"name" toml:"name"`     // name of task, mandatory
	User     string     `yaml:"user" toml:"user"`
	Commands []Cmd      `yaml:"commands" toml:"commands"`
	OnError  string     `yaml:"on_error" toml:"on_error"`
	Targets  []string   `yaml:"targets" toml:"targets"`           // optional list of targets to run task on, names or groups
	Tags     []string   `yaml:"tags" toml:"tags"`                 // optional tags for task filtering
	Options  CmdOptions `yaml:"options" toml:"options,omitempty"` // options for all commands

	sourceFile string // populated by resolveImport to track which file a task came from
}

// Target defines hosts to run commands on
type Target struct {
	Name   string        `yaml:"-" toml:"-"`           // name of target, set from the map key
	Hosts  []Destination `yaml:"hosts" toml:"hosts"`   // direct list of hosts to run commands on, no need to use inventory
	Groups []string      `yaml:"groups" toml:"groups"` // list of groups to run commands on, matches to inventory
	Names  []string      `yaml:"names" toml:"names"`   // list of host names to run commands on, matches to inventory
	Tags   []string      `yaml:"tags" toml:"tags"`     // list of tags to run commands on, matches to inventory
}

// Destination defines destination info
type Destination struct {
	Name string   `yaml:"name" toml:"name"`
	Host string   `yaml:"host" toml:"host"`
	Port int      `yaml:"port" toml:"port"`
	User string   `yaml:"user" toml:"user"`
	Tags []string `yaml:"tags" toml:"tags"`
}

// Overrides defines override for task passed from cli
type Overrides struct {
	User         string
	Inventory    string
	Environment  map[string]string
	AdHocCommand string
	SSHShell     string
	SSHTempDir   string
}

// InventoryData defines inventory data format
type InventoryData struct {
	Groups map[string][]Destination `yaml:"groups" toml:"groups"`
	Hosts  []Destination            `yaml:"hosts" toml:"hosts"`
}

const (
	allHostsGrp  = "all"
	inventoryEnv = "SPOT_INVENTORY"
)

// New creates a new PlayBook instance by loading the playbook configuration from the specified file. If the file cannot be
// found, and an ad-hoc command is specified in the overrides, a fake playbook with the ad-hoc command is created.
// The method also loads any secrets from the specified secrets provider and the inventory data from the specified
// location (if set). Returns an error if the playbook configuration cannot be loaded or parsed,
// or if the inventory data cannot be loaded.
func New(fname string, overrides *Overrides, secProvider SecretsProvider) (res *PlayBook, err error) {
	log.Printf("[DEBUG] request to load playbook %q", fname)
	res = &PlayBook{
		overrides:       overrides,
		secretsProvider: secProvider,
		lazySecrets:     &lazySecrets{provider: secProvider, reads: make(map[string]func() (string, error))},
		inventory:       &InventoryData{Groups: make(map[string][]Destination)},
	}

	// load playbook
	data, err := os.ReadFile(fname) // nolint
	if err != nil {
		log.Printf("[DEBUG] no playbook file %s found", fname)
		if overrides == nil || overrides.AdHocCommand == "" {
			return nil, err
		}
		// no config file but adhoc set, just return empty config with overrides
		inventoryLoc := os.Getenv(inventoryEnv) // default inventory location from env
		if overrides.Inventory != "" {
			inventoryLoc = overrides.Inventory // inventory set in cli overrides
		}
		if inventoryLoc == "" { // no inventory to load
			log.Printf("[INFO] no inventory loaded")
			return res, nil
		}
		// load inventory if set in cli or env
		res.inventory, err = res.loadInventory(inventoryLoc)
		if err != nil {
			return nil, fmt.Errorf("can't load inventory %s: %w", overrides.Inventory, err)
		}
		log.Printf("[INFO] inventory loaded from %s with %d hosts", inventoryLoc, len(res.inventory.Groups[allHostsGrp]))
		return res, nil
	}

	if err = unmarshalPlaybookFile(fname, data, overrides, res); err != nil {
		return nil, fmt.Errorf("can't unmarshal config: %w", err)
	}

	if err = res.checkConfig(); err != nil {
		return nil, fmt.Errorf("config %s is invalid: %w", fname, err)
	}

	log.Printf("[INFO] playbook loaded with %d tasks", len(res.Tasks))

	for i, tsk := range res.Tasks {
		for j, c := range tsk.Commands {
			// set shell (remote and local) for all commands in the task
			res.Tasks[i].Commands[j].SSHShell = res.remoteShell()
			res.Tasks[i].Commands[j].SSHTempDir = res.sshTempDir()
			res.Tasks[i].Commands[j].LocalShell = res.localShell()

			// append task's secret keys to all the commands
			res.Tasks[i].Commands[j].Options.Secrets = append(res.Tasks[i].Commands[j].Options.Secrets, tsk.Options.Secrets...)
			// append task's only_on to all the commands
			res.Tasks[i].Commands[j].Options.OnlyOn = append(res.Tasks[i].Commands[j].Options.OnlyOn, tsk.Options.OnlyOn...)

			// set bool options for all commands in the task, but only if they are set in the task to true to avoid overriding
			if tsk.Options.Local {
				res.Tasks[i].Commands[j].Options.Local = tsk.Options.Local
			}
			if tsk.Options.NoAuto {
				res.Tasks[i].Commands[j].Options.NoAuto = tsk.Options.NoAuto
			}
			if tsk.Options.IgnoreErrors {
				res.Tasks[i].Commands[j].Options.IgnoreErrors = tsk.Options.IgnoreErrors
			}
			if tsk.Options.Sudo {
				res.Tasks[i].Commands[j].Options.Sudo = tsk.Options.Sudo
			}
			// propagate sudo_password from task to commands if not already set in command
			if tsk.Options.SudoPassword != "" && res.Tasks[i].Commands[j].Options.SudoPassword == "" {
				res.Tasks[i].Commands[j].Options.SudoPassword = tsk.Options.SudoPassword
			}

			log.Printf("[DEBUG] load command %q (task: %s)", c.Name, tsk.Name)
		}
	}

	if err = res.checkSecretsFiles(); err != nil {
		return nil, fmt.Errorf("config %s is invalid: %w", fname, err)
	}

	// load secrets from secrets provider
	if secErr := res.loadSecrets(); secErr != nil {
		return nil, secErr
	}

	// load inventory if set
	inventoryLoc := os.Getenv(inventoryEnv) // default inventory location from env
	if res.Inventory != "" {
		inventoryLoc = res.Inventory // inventory set in playbook
	}
	if overrides != nil && overrides.Inventory != "" {
		inventoryLoc = overrides.Inventory // inventory set in cli overrides
	}
	if inventoryLoc != "" { // load inventory if set. if not set, assume direct hosts in targets are used
		log.Printf("[DEBUG] inventory location %q", inventoryLoc)
		res.inventory, err = res.loadInventory(inventoryLoc)
		if err != nil {
			return nil, fmt.Errorf("can't load inventory %s: %w", inventoryLoc, err)
		}
	}
	if len(res.inventory.Groups) > 0 { // even with hosts only it will make a group "all"
		log.Printf("[INFO] inventory loaded with %d hosts", len(res.inventory.Groups[allHostsGrp]))
	} else {
		log.Printf("[INFO] no inventory loaded")
	}

	// populate target names from map keys to be able to use them from caller getting back just a target
	for k, v := range res.Targets {
		v.Name = k
		res.Targets[k] = v
	}

	return res, nil
}

// unmarshalPlaybookFile is trying to parse playbook from the data bytes.
// It will try to guess format by file extension or use yaml as toml.
// First it will try to unmarshal to a complete PlayBook struct, if it fails,
// it will try to unmarshal to a SimplePlayBook struct and convert it to a complete PlayBook struct.
func unmarshalPlaybookFile(fname string, data []byte, overrides *Overrides, res *PlayBook) (err error) {

	unmarshal := func(data []byte, v any, isFull bool) error {
		pbookType := "simple"
		if isFull {
			pbookType = "full"
		}
		// try to unmarshal yml first and then toml
		switch filepath.Ext(fname) {
		case ".yml", ".yaml", "":
			yamlDecoder := yaml.NewDecoder(bytes.NewReader(data))
			yamlDecoder.KnownFields(true) // strict mode, fail on unknown fields
			if err = yamlDecoder.Decode(v); err != nil {
				return fmt.Errorf("can't unmarshal yaml playbook (%s mode) %s: %w", pbookType, fname, err)
			}
		case ".toml":
			if err = toml.Unmarshal(data, v); err != nil {
				return fmt.Errorf("can't unmarshal toml playbook %s: %w", fname, err)
			}
		default:
			return fmt.Errorf("unknown config format %s", fname)
		}
		return nil
	}

	splitIPAddress := func(inp string) (string, int) {
		host, portStr, e := net.SplitHostPort(inp)
		if e != nil {
			return inp, 22
		}
		port, e := strconv.Atoi(portStr)
		if e != nil {
			return host, 22
		}
		return host, port
	}

	errs := new(multierror.Error)
	if err = unmarshal(data, res, true); err == nil && len(res.Tasks) > 0 {
		tasks, err := resolveImports(res.Tasks, filepath.Dir(fname))
		if err != nil {
			return fmt.Errorf("can't parse config %s: %w", fname, err)
		}
		res.Tasks = tasks
		return nil
	}
	errs = multierror.Append(errs, err)

	simple := &SimplePlayBook{}
	err = unmarshal(data, simple, false)
	if err == nil && len(simple.Task) > 0 {
		// success, this is SimplePlayBook config, convert it to full PlayBook config.
		// copy the top-level fields explicitly instead of relying on the partial decode of the failed
		// full-parse attempt above, which is fragile and undefined for the toml path
		res.Inventory = simple.Inventory
		res.User = simple.User
		res.SSHKey = simple.SSHKey
		res.SSHShell = simple.SSHShell
		res.SSHTempDir = simple.SSHTempDir
		res.LocalShell = simple.LocalShell
		// simple playbook is a single task; carry its options so they propagate to all commands
		res.Tasks = []Task{{Commands: simple.Task, Options: simple.Options}}
		res.Tasks[0].Name = "default" // we have only one task, set it as default

		hasInventory := simple.Inventory != "" || (overrides != nil && overrides.Inventory != "") || os.Getenv(inventoryEnv) != ""

		target := Target{}
		targets := append([]string{}, simple.Targets...)
		if simple.Target != "" {
			targets = append(targets, simple.Target) // append target from simple playbook
		}

		for _, t := range targets {
			hasPort := strings.Contains(t, ":")
			switch {
			case hasPort:
				ip, port := splitIPAddress(t)
				target.Hosts = append(target.Hosts, Destination{Host: ip, Port: port}) // set as hosts in case of ip:port
				log.Printf("[DEBUG] set target host %s:%d", ip, port)
			case hasInventory:
				target.Names = append(target.Names, t) // set as names in case of just name and inventory is set
				log.Printf("[DEBUG] set target name %s", t)
			default: // set as host with :22 in case of just name and no inventory
				target.Hosts = append(target.Hosts, Destination{Host: t, Port: 22})
				log.Printf("[DEBUG] set target host %s:22", t)
			}
		}
		res.Targets = map[string]Target{"default": target}
		return nil
	}
	errs = multierror.Append(errs, err)

	return errs.ErrorOrNil()
}

// resolveImports walks the task list and expands any top-level import directives inline.
// Imported files must be flat task lists; nested imports are rejected.
// Paths are resolved relative to the baseDir of the importing file.
func resolveImports(tasks []Task, baseDir string) ([]Task, error) {
	var result []Task
	for _, t := range tasks {
		if t.Import == "" {
			result = append(result, t)
			continue
		}
		if err := checkImportEntry(t); err != nil {
			return nil, err
		}
		imported, err := resolveImport(t, baseDir)
		if err != nil {
			return nil, err
		}
		result = append(result, imported...)
	}
	return result, nil
}

// checkImportEntry verifies that a task entry with import does not carry other task fields.
func checkImportEntry(t Task) error {
	t.sourceFile = "" // zero out internal fields before comparison
	if !reflect.DeepEqual(t, Task{Import: t.Import}) {
		return fmt.Errorf("import %q must not include other task fields", t.Import)
	}
	return nil
}

// resolveImport resolves a single import directive.
func resolveImport(t Task, baseDir string) ([]Task, error) {
	if filepath.IsAbs(t.Import) {
		return nil, fmt.Errorf("import path %q must be relative", t.Import)
	}
	importPath := filepath.Join(baseDir, t.Import)

	data, err := os.ReadFile(importPath) // nolint
	if err != nil {
		return nil, fmt.Errorf("can't read import %q: %w", t.Import, err)
	}

	imported, err := parseImportFile(importPath, data)
	if err != nil {
		return nil, err
	}

	for _, importedTask := range imported {
		if importedTask.Import != "" {
			return nil, fmt.Errorf("import file %s contains nested import of %q", importPath, importedTask.Import)
		}
	}

	for i := range imported {
		imported[i].sourceFile = importPath
	}

	return imported, nil
}

// checkUniqueTaskNames returns an error if any two tasks share the same name (case-insensitive).
// if tasks have sourceFile set, the error includes file names.
func checkUniqueTaskNames(tasks []Task) error {
	for i, t := range tasks {
		if t.Name == "" {
			continue
		}
		for _, prev := range tasks[:i] {
			if !strings.EqualFold(t.Name, prev.Name) {
				continue
			}
			f := prev.sourceFile
			if f != "" && t.sourceFile != "" && f != t.sourceFile {
				return fmt.Errorf("duplicate task name %q (files: %s, %s)", t.Name, f, t.sourceFile)
			}
			if f == "" {
				f = t.sourceFile
			}
			if f != "" {
				return fmt.Errorf("duplicate task name %q (file: %s)", t.Name, f)
			}
			return fmt.Errorf("duplicate task name %q", t.Name)
		}
	}
	return nil
}

// parseImportFile reads an import file and returns the list of tasks.
// The file must contain a top-level "tasks" key with a list of task definitions.
// Format is detected by file extension (YAML or TOML).
func parseImportFile(fname string, data []byte) ([]Task, error) {
	var imp struct {
		Tasks []Task `yaml:"tasks" toml:"tasks"`
	}

	switch filepath.Ext(fname) {
	case ".yml", ".yaml", "":
		yamlDecoder := yaml.NewDecoder(bytes.NewReader(data))
		yamlDecoder.KnownFields(true)
		if err := yamlDecoder.Decode(&imp); err != nil && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("can't parse import file %s: %w", fname, err)
		}
	case ".toml":
		if err := toml.NewDecoder(bytes.NewReader(data)).DisallowUnknownFields().Decode(&imp); err != nil {
			return nil, fmt.Errorf("can't parse import file %s: %w", fname, err)
		}
	default:
		return nil, fmt.Errorf("unknown format for import file %s", fname)
	}

	if len(imp.Tasks) == 0 {
		return nil, fmt.Errorf("import file %s has no tasks", fname)
	}

	if err := checkUniqueTaskNames(imp.Tasks); err != nil {
		return nil, fmt.Errorf("import file %s: %w", fname, err)
	}

	return imp.Tasks, nil
}

// AllTasks returns the playbook's list of tasks.
// This method performs a deep copy of the tasks to avoid side effects of overrides on the original config.
func (p *PlayBook) AllTasks() []Task {
	cp := deepcopy.Copy(p.Tasks)
	res, ok := cp.([]Task)
	if !ok {
		// this should never happen
		return p.Tasks
	}

	return res
}

// Task returns the task with the specified name from the playbook's list of tasks. If the name is "ad-hoc" and an ad-hoc
// command is specified in the playbook's overrides, a fake task with a single command is created.
// The method performs a deep copy of the task to avoid side effects of overrides on the original config and also applies
// any overrides for the user and environment variables to the task and its commands.
// Returns an error if the task cannot be found or copied.
func (p *PlayBook) Task(name string) (*Task, error) {
	searchTask := func(tsk []Task, name string) (*Task, error) {
		if name == "ad-hoc" && p.overrides.AdHocCommand != "" {
			// special case for ad-hoc command, make a fake task with a single command from overrides.AdHocCommand
			return &Task{Name: "ad-hoc", Commands: []Cmd{
				{Name: "ad-hoc", Script: p.overrides.AdHocCommand,
					SSHShell: p.remoteShell(), SSHTempDir: p.sshTempDir(), LocalShell: p.localShell()}}}, nil
		}
		for _, t := range tsk {
			if strings.EqualFold(t.Name, name) {
				return &t, nil
			}
		}
		return nil, fmt.Errorf("task %q not found", name)
	}

	t, err := searchTask(p.Tasks, name)
	if err != nil {
		return nil, err
	}

	cp := deepcopy.Copy(t) // deep copy to avoid side effects of overrides on original config
	res, ok := cp.(*Task)
	if !ok {
		return nil, fmt.Errorf("can't copy task %s", name)
	}

	res.Name = name

	// apply overrides of user
	if p.overrides != nil && p.overrides.User != "" {
		res.User = p.overrides.User
	}

	// apply overrides of environment variables, to each command
	if p.overrides != nil && p.overrides.Environment != nil {
		for envKey, envVal := range p.overrides.Environment {
			for cmdIdx := range res.Commands {
				if res.Commands[cmdIdx].Environment == nil {
					res.Commands[cmdIdx].Environment = make(map[string]string)
				}
				res.Commands[cmdIdx].Environment[envKey] = envVal
			}
		}
	}

	return res, nil
}

// TasksByTag returns names of tasks matching the given tag (case-insensitive).
func (p *PlayBook) TasksByTag(tag string) []string {
	var result []string
	for _, t := range p.Tasks {
		for _, tt := range t.Tags {
			if strings.EqualFold(tt, tag) {
				result = append(result, t.Name)
				break
			}
		}
	}
	return result
}

// TargetHosts returns target hosts for given target name.
func (p *PlayBook) TargetHosts(name string) ([]Destination, error) {

	userOverride := func(u string) string {
		// apply overrides of user
		if p.overrides != nil && p.overrides.User != "" {
			return p.overrides.User
		}
		// no overrides, use user from target if set
		if u != "" {
			return u
		}
		// no overrides, no user in target, use default from playbook
		return p.User
	}

	tgExtractor := newTargetExtractor(p.Targets, p.User, p.inventory)
	res, err := tgExtractor.Destinations(name)
	if err != nil {
		return nil, err
	}

	for i, h := range res {
		if h.Port == 0 {
			h.Port = 22 // the default port is 22 if not set
		}
		h.User = userOverride(h.User)
		res[i] = h
	}

	return res, nil
}

// AllSecretValues returns all secret values from all tasks and all commands.
// It is used to mask Secrets in logs. Escaped forms of the values are included too, for masking.
func (p *PlayBook) AllSecretValues() []string {
	res := make([]string, 0, len(p.secrets))
	for _, secret := range p.secrets {
		// sh, bash and dash join the lines with spaces in an unquoted "echo setvar NAME=${NAME}"
		joined := strings.Join(strings.FieldsFunc(secret, func(r rune) bool { return strings.ContainsRune(" \t\n", r) }), " ")

		// commands carry secrets escaped: in double quotes by getSecrets, or by genEnv when a script exports one, and
		// a single-line command has those in single quotes. a sudo password and a line command text are in single
		// quotes only. the --dbg "run ssh command %q" line in pkg/executor/remote.go quotes the command again
		forms := make([]string, 0, 22)
		for _, v := range []string{secret, joined, strings.TrimSpace(joined)} { // a captured variable is trimmed
			forms = append(forms, shellquote.SedReplacement(v))
			for _, f := range []string{v, secretQuoter.Replace(v), p.quoteInner(v)} {
				forms = append(forms, f, shellquote.Single(f))
			}
		}
		forms = append(forms, p.echoJoined(secret))
		for _, form := range forms {
			stripped := strings.TrimRight(form, "\n") // what "$(...)" leaves of it
			if stripped == "" {
				continue
			}
			for _, f := range []string{form, stripped} {
				res = append(res, f, p.quoteInner(f))
			}
		}
	}
	slices.Sort(res)
	return slices.Compact(res)
}

// echoJoined returns the lines of s the way the echo command reports its output
func (p *PlayBook) echoJoined(s string) string {
	var lines []string
	for line := range strings.SplitSeq(s, "\n") {
		if line = strings.TrimSuffix(line, "\r"); line != "" {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "; ")
}

// quoteInner returns s as %q prints it, without the outer quotes
func (p *PlayBook) quoteInner(s string) string {
	quoted := strconv.Quote(s)
	return quoted[1 : len(quoted)-1]
}

// Secret returns the value of the key from the secrets provider. It is read on demand, once per playbook,
// errors included, and is not a part of AllSecretValues.
func (p *PlayBook) Secret(key string) (string, error) {
	if p.lazySecrets == nil || p.lazySecrets.provider == nil {
		return "", errors.New("secrets provider is not set")
	}
	return p.lazySecrets.get(key)
}

// UpdateTasksTargets updates the targets of all tasks in the playbook with the values from the specified map of variables.
// The method is used to replace variables in the targets of tasks with their actual values and this way provide dynamic targets.
func (p *PlayBook) UpdateTasksTargets(vars map[string]string) {
	for i, task := range p.Tasks {
		targets := []string{}
		for _, tg := range task.Targets {
			if len(tg) > 1 && strings.HasPrefix(tg, "$") {
				if vars == nil {
					continue
				}
				if v, ok := vars[tg[1:]]; ok {
					log.Printf("[DEBUG] set target %s to %q", tg, v)
					targets = append(targets, v)
				}
				continue
			}
			targets = append(targets, tg)
		}
		p.Tasks[i].Targets = targets
	}
}

// UpdateRegisteredVars takes the list of registered vars from the caller handling task execution
// and updates the environment variables of all commands in the playbook with the values from the list.
func (p *PlayBook) UpdateRegisteredVars(vars map[string]string) {
	if len(vars) == 0 {
		return
	}
	log.Printf("[DEBUG] update registered vars %+v", vars)
	for k, v := range vars {
		for _, tsk := range p.Tasks {
			for i, c := range tsk.Commands {
				env := c.Environment
				if env == nil {
					env = make(map[string]string)
				}
				if _, ok := env[k]; ok { // don't allow override already set vars. TODO: not sure if this is correct
					continue
				}
				env[k] = v
				tsk.Commands[i].Environment = env
			}
		}
	}
}

// loadInventory loads the inventory data from the specified location (file or URL) and returns it as an InventoryData struct.
// The inventory data is parsed as either YAML or TOML, depending on the file extension.
// The method also performs some additional processing on the inventory data:
// - It creates a group "all" that contains all hosts from all groups.
// - It sorts the hosts in the "all" group by host name for predictable order in tests and processing.
// - It sets default port and user values for all inventory groups if not already set.
// Returns an error if the inventory data cannot be loaded or parsed, or if the "all" group is reserved for all hosts.
func (p *PlayBook) loadInventory(loc string) (*InventoryData, error) {

	reader := func(loc string) (r io.ReadCloser, err error) {
		// get reader for inventory file or url
		switch {
		case strings.HasPrefix(loc, "http"): // location is a url
			client := &http.Client{Timeout: 10 * time.Second}
			resp, err := client.Get(loc)
			if err != nil {
				return nil, fmt.Errorf("can't get inventory from http %s: %w", loc, err)
			}
			if resp.StatusCode != http.StatusOK {
				return nil, fmt.Errorf("can't get inventory from http %s, status: %s", loc, resp.Status)
			}
			return resp.Body, nil
		default: // location is a file
			f, err := os.Open(loc) // nolint
			if err != nil {
				return nil, fmt.Errorf("can't open inventory file %s: %w", loc, err)
			}
			return f, nil
		}
	}

	rdr, err := reader(loc) // inventory ReadCloser, has to be closed
	if err != nil {
		return nil, err
	}
	defer rdr.Close() // nolint

	var data InventoryData
	if !strings.HasSuffix(loc, ".toml") {
		// we assume it is yaml. Can't do strict check, as we can have urls without any extension
		if err = yaml.NewDecoder(rdr).Decode(&data); err != nil {
			return nil, fmt.Errorf("can't parse inventory %s: %w", loc, err)
		}
	} else {
		if err = toml.NewDecoder(rdr).Decode(&data); err != nil {
			return nil, fmt.Errorf("can't parse inventory %s: %w", loc, err)
		}
	}

	if len(data.Groups[allHostsGrp]) > 0 {
		return nil, fmt.Errorf("group %q is reserved for all hosts", allHostsGrp)
	}

	if len(data.Groups) > 0 {
		// create group "all" with all hosts from all groups
		data.Groups[allHostsGrp] = []Destination{}
		for key, g := range data.Groups {
			if key == "all" {
				continue
			}
			data.Groups[allHostsGrp] = append(data.Groups[allHostsGrp], g...)
		}
	}
	if len(data.Hosts) > 0 {
		// add hosts to group "all"
		if data.Groups == nil {
			data.Groups = make(map[string][]Destination)
		}
		if _, ok := data.Groups[allHostsGrp]; !ok {
			data.Groups[allHostsGrp] = []Destination{}
		}
		data.Groups[allHostsGrp] = append(data.Groups[allHostsGrp], data.Hosts...)
	}
	// sort hosts in group "all" by host name, for predictable order in tests and in the processing
	sort.Slice(data.Groups[allHostsGrp], func(i, j int) bool {
		return data.Groups[allHostsGrp][i].Host < data.Groups[allHostsGrp][j].Host
	})

	// set default port and user if not set for all inventory groups
	for _, gr := range data.Groups {
		for i := range gr {
			if gr[i].Port == 0 {
				gr[i].Port = 22 // the default port is 22 if not set
			}
			if gr[i].User == "" {
				gr[i].User = p.User // default user is playbook's user or override, if not set by inventory
			}
		}
	}

	return &data, nil
}

// checkConfig validates the PlayBook configuration by ensuring that:
// - all tasks have unique names and no empty names
// - all commands have a single type set
// - the target set is not called "all"
// - ssh_temp is an absolute path with no special characters
// Returns an error if any of these conditions are not met.
func (p *PlayBook) checkConfig() error {

	if err := CheckTempDir(p.sshTempDir()); err != nil {
		return fmt.Errorf("ssh_temp %w", err)
	}

	for _, t := range p.Tasks {
		if t.Name == "" {
			return fmt.Errorf("task name is required")
		}
	}
	if err := checkUniqueTaskNames(p.Tasks); err != nil {
		return err
	}

	// check what all commands have a single type set
	for _, t := range p.Tasks {
		if len(t.Commands) == 0 {
			return fmt.Errorf("task %q has no commands", t.Name)
		}
		for _, c := range t.Commands {
			if err := c.validate(); err != nil {
				return fmt.Errorf("task %q rejected, invalid command %q: %w", t.Name, c.Name, err)
			}
		}
	}

	// check what target set is not called "all"
	for k := range p.Targets {
		if strings.EqualFold(k, allHostsGrp) {
			return fmt.Errorf("target %q is reserved for all hosts", allHostsGrp)
		}
	}

	return nil
}

// checkSecretsFiles rejects options secrets_file can't run with, task options included.
func (p *PlayBook) checkSecretsFiles() error {
	for _, t := range p.Tasks {
		for _, c := range t.Commands {
			if c.SecretsFile != nil && (c.Options.Local || c.Options.Sudo) {
				return fmt.Errorf("task %q rejected, invalid command %q: secrets_file doesn't support local and sudo options",
					t.Name, c.Name)
			}
		}
	}
	return nil
}

// loadSecrets loads secrets from secrets provider and stores them in secrets map
func (p *PlayBook) loadSecrets() error {
	// check if secrets are defined in playbook
	secretsCount := 0
	for _, t := range p.Tasks {
		for _, c := range t.Commands {
			if c.Options.NoAuto {
				continue // skip commands with noauto flag
			}
			secretsCount += len(c.Options.Secrets)
		}
	}

	if p.secretsProvider == nil && secretsCount == 0 {
		return nil
	}
	if p.secretsProvider == nil && secretsCount > 0 {
		return fmt.Errorf("secrets are defined in playbook (%d secrets), but provider is not set", secretsCount)
	}

	if p.secrets == nil {
		p.secrets = make(map[string]string)
	}

	// collect Secrets from all command's, retrieve them from provider and store in the secrets map
	for _, t := range p.Tasks {
		for i, c := range t.Commands {
			for _, key := range c.Options.Secrets {
				val, err := p.secretsProvider.Get(key)
				if err != nil {
					return fmt.Errorf("can't get secret %q defined in task %q, command %q: %w", key, t.Name, c.Name, err)
				}
				p.secrets[key] = val // store secret in the secrets map of playbook
				if c.Secrets == nil {
					c.Secrets = make(map[string]string)
				}
				c.Secrets[key] = val // store secret in the secrets map of command
			}
			t.Commands[i] = c
		}
	}
	return nil
}

// remoteShell returns the remoteShell to use for SSH commands, using overrides if set, or playbook's remoteShell if not.
func (p *PlayBook) remoteShell() string {
	if p.overrides != nil && p.overrides.SSHShell != "" {
		return p.overrides.SSHShell
	}
	if p.SSHShell != "" {
		return p.SSHShell
	}
	return "/bin/sh"
}

func (p *PlayBook) sshTempDir() string {
	if p.overrides != nil && p.overrides.SSHTempDir != "" {
		return p.overrides.SSHTempDir
	}
	if p.SSHTempDir != "" {
		return p.SSHTempDir
	}
	return "/tmp"
}

// localShell returns the local shell to use for local commands, using playbook's localShell if set,
// or default to env:SHELL if not. If SHELL is not set in envs, it defaults to /bin/sh.
func (p *PlayBook) localShell() string {
	if p.LocalShell != "" {
		return p.LocalShell
	}
	res := os.Getenv("SHELL")
	if res != "" {
		return res
	}
	return "/bin/sh"
}
