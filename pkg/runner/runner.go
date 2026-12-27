package runner

//go:generate moq -out mocks/executor.go -pkg mocks -skip-ensure -fmt goimports ../executor Interface

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"regexp"
	"slices"
	"strings"
	"sync"
	"text/template"
	"time"

	"github.com/go-pkgz/stringutils"
	"github.com/go-pkgz/syncs"

	"github.com/umputun/spot/pkg/config"
	"github.com/umputun/spot/pkg/config/deepcopy"
	"github.com/umputun/spot/pkg/executor"
)

//go:generate moq -out mocks/connector.go -pkg mocks -skip-ensure -fmt goimports . Connector
//go:generate moq -out mocks/playbook.go -pkg mocks -skip-ensure -fmt goimports . Playbook
//go:generate moq -out mocks/private_writer.go -pkg mocks -skip-ensure -fmt goimports . privateWriter:PrivateWriterMock

// Process is a struct that holds the information needed to run a process.
// It responsible for running a task on a target hosts.
type Process struct {
	Concurrency int
	Connector   Connector
	Playbook    Playbook
	Logs        executor.Logs
	Verbose     bool
	Verbose2    bool
	Dry         bool
	Local       bool
	SSHShell    string
	SSHTempDir  string

	Skip []string
	Only []string
}

// Connector is an interface for connecting to a host, and returning remote executer.
type Connector interface {
	Connect(ctx context.Context, hostAddr, hostName, user string) (*executor.Remote, error)
}

// Playbook is an interface for getting task and target information from playbook.
type Playbook interface {
	AllTasks() []config.Task
	Task(name string) (*config.Task, error)
	TasksByTag(tag string) []string
	TargetHosts(name string) ([]config.Destination, error)
	AllSecretValues() []string
	Secret(key string) (string, error)
	UpdateTasksTargets(vars map[string]string)
	UpdateRegisteredVars(vars map[string]string)
}

// privateWriter is the part of a remote connection used to install secrets files.
type privateWriter interface {
	HostVerified() bool
	WritePrivateFile(ctx context.Context, remote string, content []byte) error
}

// ProcResp holds the information about processed commands and hosts.
type ProcResp struct {
	Vars       map[string]string
	Registered map[string]string
	Commands   int
	Hosts      int
}

// taskOnHostResp is the response from runTaskOnHost.
type taskOnHostResp struct {
	count      int
	vars       map[string]string
	registered map[string]string
}

// Run runs a task for a set of target hosts. Runs in parallel with limited concurrency,
// each host is processed in separate goroutine. Returns ProcResp with the information about processed commands and hosts
// plus vars from all thr commands.
func (p *Process) Run(ctx context.Context, task, target string) (s ProcResp, err error) {
	tsk, err := p.Playbook.Task(task)
	if err != nil {
		return ProcResp{}, fmt.Errorf("can't get task %s: %w", task, err)
	}
	log.Printf("[DEBUG] task %q has %d commands", task, len(tsk.Commands))

	allVars := make(map[string]string)
	allRegistered := make(map[string]string)
	targetHosts, err := p.Playbook.TargetHosts(target)
	if err != nil {
		return ProcResp{}, fmt.Errorf("can't get target %s: %w", target, err)
	}

	// in local mode, replace all target hosts with single localhost entry
	if p.Local {
		targetHosts = []config.Destination{{Host: "localhost", Name: "localhost", Port: 0, User: ""}}
		log.Printf("[DEBUG] local mode - using localhost as single target")
	}
	log.Printf("[DEBUG] target hosts (%d) %+v", len(targetHosts), targetHosts)

	maxCommands := 0
	lock := sync.Mutex{}

	wg := syncs.NewErrSizedGroup(p.Concurrency, syncs.Context(ctx), syncs.Preemptive)
	for _, host := range targetHosts {
		wg.Go(func() error {
			user := host.User // default user from target
			if tsk.User != "" {
				user = tsk.User // override user from task if any set
			}
			resp, e := p.runTaskOnHost(ctx, tsk, fmt.Sprintf("%s:%d", host.Host, host.Port), host.Name, user)

			lock.Lock()
			// report the fullest run across hosts, since a host may skip or fail some commands
			maxCommands = max(maxCommands, resp.count)
			if e != nil {
				errLog := p.Logs.WithHost(host.Host, host.Name).Err
				errLog.Write([]byte(e.Error())) // nolint
			}
			maps.Copy(allVars, resp.vars)
			maps.Copy(allRegistered, resp.registered)
			lock.Unlock()

			return e
		})
	}
	err = wg.Wait()

	// execute on-error command if any error occurred during task execution and on-error command is defined
	if err != nil && tsk.OnError != "" {
		p.onError(ctx, err)
	}

	return ProcResp{
		Hosts:      len(targetHosts),
		Commands:   maxCommands,
		Vars:       allVars,
		Registered: allRegistered,
	}, err
}

// Gen generates the list target hosts for a given target, applying templates.
func (p *Process) Gen(targets []string, tmplRdr io.Reader, respWr io.Writer) error {

	targetHosts := []config.Destination{}
	for _, target := range targets {
		hosts, err := p.Playbook.TargetHosts(target)
		if err != nil {
			return fmt.Errorf("can't get target %s: %w", target, err)
		}
		targetHosts = append(targetHosts, hosts...)
	}
	log.Printf("[DEBUG] target hosts (%d) %+v", len(targetHosts), targetHosts)

	// if no reader provided, just encode target hosts as json
	if tmplRdr == nil {
		return json.NewEncoder(respWr).Encode(targetHosts)
	}

	templateBytes, err := io.ReadAll(tmplRdr)
	if err != nil {
		return fmt.Errorf("can't read template: %w", err)
	}

	tmpl, err := template.New("spot").Parse(string(templateBytes))
	if err != nil {
		return fmt.Errorf("can't parse template: %w", err)
	}
	if err = tmpl.Execute(respWr, targetHosts); err != nil {
		return fmt.Errorf("can't execute template: %w", err)
	}

	return nil
}

// runTaskOnHost executes all commands of a task on a target host. hostAddr can be a remote host or localhost with port.
// returns number of executed commands, vars from all commands and error if any.
func (p *Process) runTaskOnHost(ctx context.Context, tsk *config.Task, hostAddr, hostName, user string) (taskOnHostResp, error) {
	report := func(hostAddr, hostName, f string, vals ...any) {
		p.Logs.WithHost(hostAddr, hostName).Info.Printf(f, vals...)
	}
	since := func(st time.Time) time.Duration { return time.Since(st).Truncate(time.Millisecond) }

	stTask := time.Now()

	var remote executor.Interface
	var writer privateWriter
	if p.anyRemoteCommand(tsk) && !p.Local {
		// make remote executor only if there is a remote command in the task and not in local mode
		conn, err := p.Connector.Connect(ctx, hostAddr, hostName, user)
		if err != nil {
			if hostName != "" {
				return taskOnHostResp{}, fmt.Errorf("can't connect to %s, user: %s: %w", hostName, user, err)
			}
			return taskOnHostResp{}, err
		}
		remote, writer = conn, conn
		defer remote.Close()
		report(hostAddr, hostName, "run task %q, commands: %d\n", tsk.Name, len(tsk.Commands))
	} else {
		report("localhost", "", "run task %q, commands: %d (local)\n", tsk.Name, len(tsk.Commands))
	}

	resp := taskOnHostResp{vars: make(map[string]string), registered: make(map[string]string)}

	// copy task to prevent one task on hostA modifying task on hostB as it does updateVars
	activeTask := deepcopy.Copy(*tsk).(config.Task)
	// set the active user to the task itself. this is done to match the passed user for any upstream handlers,
	// for example, SPOT_REMOTE_USER env var is using task.User and expected to be set to the one used to connect to the host
	activeTask.User = user
	for i := range activeTask.Commands {
		if activeTask.Commands[i].Captured == nil { // an on-exit command shares it with its command, as it does the environment
			activeTask.Commands[i].Captured = make(map[string]bool)
		}
	}

	onExitCmds := []execCmd{}
	var taskErr error
	for _, cmd := range activeTask.Commands {
		if !p.shouldRunCmd(cmd, hostName, hostAddr) {
			continue
		}

		log.Printf("[INFO] %s", p.infoMessage(cmd, hostAddr, hostName))
		stCmd := time.Now()

		ec := execCmd{cmd: cmd, hostAddr: hostAddr, hostName: hostName, tsk: &activeTask, exec: remote,
			verbose: p.Verbose, verbose2: p.Verbose2, sshShell: p.SSHShell, sshTmpDir: p.tempDir(cmd), onExit: cmd.OnExit,
			dry: p.Dry, secret: p.Playbook.Secret, writer: writer}
		ec = p.pickCmdExecutor(cmd, ec, hostAddr, hostName) // pick executor on dry run or local command

		repHostAddr, repHostName := ec.hostAddr, ec.hostName
		if cmd.Options.Local || p.Local {
			repHostAddr = "localhost"
			repHostName = ""
		}

		if ec.verbose {
			report(repHostAddr, repHostName, "run command %q", cmd.Name)
		}

		exResp, err := p.execCommand(ctx, ec)
		if exResp.onExit.cmd.Name != "" { // we have on-exit command, save it for later execution
			// this is intentionally before error check, we want to run on-exit command even if the main command failed
			onExitCmds = append(onExitCmds, exResp.onExit)
		}
		if err != nil {
			if !cmd.Options.IgnoreErrors {
				taskErr = fmt.Errorf("failed command %q on host %s (%s): %w", cmd.Name, ec.hostAddr, ec.hostName, err)
				break
			}
			report(ec.hostAddr, ec.hostName, "failed command %q%s (%v)", cmd.Name, exResp.details, since(stCmd))
			continue
		}

		p.updateVars(exResp.vars, cmd, &activeTask)   // set variables from command output to all commands env in task
		maps.Copy(resp.registered, exResp.registered) // store registered variables from command output
		if exResp.verbose != "" && ec.verbose2 {
			report(repHostAddr, repHostName, "%s", p.scriptPreview(exResp.verbose))
		}

		// we don't want to print multiline script name in logs
		// from: completed command "test" {script: /bin/sh -c /tmp/.spot-7113416067113199616/spot-script2358478823} (17ms)
		// we make: completed command "test" {script: /bin/sh -c [multiline script]} (17ms)
		pattern := `(\{script: .+ -c ).+/spot-script.+}`
		re := regexp.MustCompile(pattern)
		details := re.ReplaceAllString(exResp.details, "${1}[multiline script]}")
		report(repHostAddr, repHostName, "completed command %q%s (%v)", cmd.Name, details, since(stCmd))

		resp.count++
		maps.Copy(resp.vars, exResp.vars)
	}

	// run on-exit commands if any, also when the task failed
	if len(onExitCmds) > 0 {
		log.Printf("[INFO] run %d on-exit commands for %q on %s", len(onExitCmds), tsk.Name, hostAddr)
	}
	for _, ec := range onExitCmds {
		_, err := ec.Script(ctx)
		if err == nil {
			continue
		}
		report(ec.hostAddr, ec.hostName, "failed on-exit command %q (%v)", ec.cmd.Name, err)
		if taskErr == nil && !ec.cmd.Options.IgnoreErrors {
			taskErr = fmt.Errorf("failed command %q on host %s (%s): %w", ec.cmd.Name, ec.hostAddr, ec.hostName, err)
		}
	}
	if taskErr != nil {
		return resp, taskErr
	}

	if p.anyRemoteCommand(&activeTask) && !p.Local {
		report(hostAddr, hostName, "completed task %q, commands: %d (%v)\n", activeTask.Name, resp.count, since(stTask))
	} else {
		report("localhost", "", "completed task %q, commands: %d (%v)\n",
			activeTask.Name, resp.count, since(stTask))
	}

	return resp, nil
}

// scriptPreview masks the whole script first, as the line prefix would split a multi-line secret.
func (p *Process) scriptPreview(script string) string {
	header, body, _ := strings.Cut(p.Logs.Mask(script), "\n")
	res := strings.Builder{}
	res.WriteString(header + "\n")
	for l := range strings.SplitSeq(body, "\n") {
		if strings.TrimSpace(l) != "" {
			res.WriteString(" + " + l + "\n")
		}
	}
	return res.String()
}

// execCommand executes a single command on a target host.
// It detects the command type based on the fields what are set.
// Even if multiple fields for multiple commands are set, only one will be executed.
func (p *Process) execCommand(ctx context.Context, ec execCmd) (resp execCmdResp, err error) {

	if ec.cmd.OnExit != "" {
		// register on-exit command if any set, unless the condition of the command didn't pass
		defer func() {
			if ec.passed != nil {
				if !*ec.passed {
					return
				}
				ec.cmd.Condition = "" // the command could change what it checks, so it isn't checked again
			}
			// we need to defer it because it changes the command name and script
			log.Printf("[DEBUG] defer execution on_exit script on %s for %s", ec.hostAddr, ec.cmd.Name)
			tmpl := ec.templater()
			ec.cmd.Register = slices.Clone(ec.cmd.Register)
			for i, name := range ec.cmd.Register { // {SPOT_COMMAND} in a name is the command, not its on_exit
				if resolved := tmpl.apply(name); varNameRe.MatchString(resolved) {
					ec.cmd.Register[i] = resolved
				}
			}
			// use the same executor as for the main command but with different script and name
			ec.cmd.Name = "on exit for " + ec.cmd.Name
			ec.cmd.Script = ec.cmd.OnExit
			ec.cmd.OnExit = "" // prevent recursion
			resp.onExit = ec
		}()
	}

	if loop := ec.templater().envLoop(); loop != "" {
		return resp, ec.errorFmt("env values refer to each other: %s", loop)
	}

	switch {
	case ec.cmd.Script != "":
		log.Printf("[DEBUG] execute script %q on %s", ec.cmd.Name, ec.hostAddr)
		return ec.Script(ctx)
	case ec.cmd.Copy.Source != "" && ec.cmd.Copy.Dest != "":
		log.Printf("[DEBUG] copy file to %s", ec.hostAddr)
		return ec.Copy(ctx)
	case len(ec.cmd.MCopy) > 0:
		log.Printf("[DEBUG] copy multiple files to %s", ec.hostAddr)
		return ec.Mcopy(ctx)
	case ec.cmd.Sync.Source != "" && ec.cmd.Sync.Dest != "":
		log.Printf("[DEBUG] sync files to %s", ec.hostAddr)
		return ec.Sync(ctx)
	case len(ec.cmd.MSync) > 0:
		log.Printf("[DEBUG] sync multiple locations to %s", ec.hostAddr)
		return ec.Msync(ctx)
	case ec.cmd.Delete.Location != "":
		log.Printf("[DEBUG] delete files on %s", ec.hostAddr)
		return ec.Delete(ctx)
	case len(ec.cmd.MDelete) > 0:
		log.Printf("[DEBUG] delete multiple files on %s", ec.hostAddr)
		return ec.MDelete(ctx)
	case ec.cmd.Wait.Command != "":
		log.Printf("[DEBUG] wait for command on %s", ec.hostAddr)
		return ec.Wait(ctx)
	case ec.cmd.Echo != "":
		log.Printf("[DEBUG] echo on %s", ec.hostAddr)
		return ec.Echo(ctx)
	case ec.cmd.Line.File != "" && ec.cmd.Line.Match != "":
		log.Printf("[DEBUG] line manipulation on %s", ec.hostAddr)
		return ec.Line(ctx)
	case ec.cmd.SecretsFile != nil:
		log.Printf("[DEBUG] install secrets file on %s", ec.hostAddr)
		return ec.SecretsFile(ctx)
	default:
		return execCmdResp{}, fmt.Errorf("unknown command %q", ec.cmd.Name)
	}
}

// pickCmdExecutor returns executor for dry run or local command, otherwise returns the default executor.
func (p *Process) pickCmdExecutor(cmd config.Cmd, ec execCmd, hostAddr, hostName string) execCmd {
	if p.Dry {
		log.Printf("[DEBUG] run dry command %q", cmd.Name)
		if cmd.Options.Local || p.Local {
			ec.exec = executor.NewDry(p.Logs.WithHost("localhost", ""))
		} else {
			ec.exec = executor.NewDry(p.Logs.WithHost(hostAddr, hostName))
		}
		return ec
	}
	if cmd.Options.Local || p.Local {
		log.Printf("[DEBUG] run local command %q", cmd.Name)
		ec.exec = executor.NewLocal(p.Logs.WithHost("localhost", ""))
		return ec
	}
	return ec
}

// onError executes on-error command locally if any error occurred during task execution and on-error command is defined
func (p *Process) onError(ctx context.Context, err error) {

	// unwrapError unwraps error to get execCmdErr with all details about command execution
	unwrapError := func(err error) (execCmdErr, bool) {
		execErr := &execCmdErr{}
		if errors.As(err, &execErr) {
			return *execErr, true
		}
		multiErr := &syncs.MultiError{}
		if errors.As(err, &multiErr) {
			for _, e := range multiErr.Errors() {
				if errors.As(e, &execErr) {
					// we need only the first error as we don't need to execute
					// on-error command multiple times if multiple commands failed
					return *execErr, true
				}
			}
		}
		return execCmdErr{}, false
	}

	execErr, ok := unwrapError(err)
	if !ok {
		log.Printf("[WARN] can't unwrap error: %v", err)
		return
	}

	ec := execCmd{
		tsk: execErr.exec.tsk,
		cmd: config.Cmd{
			Name:   execErr.exec.tsk.Name,
			Script: execErr.exec.tsk.OnError,
			Options: config.CmdOptions{Local: true, // force local execution for on-error command
				Secrets: execErr.exec.cmd.Options.Secrets},
			SSHShell:    "/bin/sh", // local run always with /bin/sh
			Environment: execErr.exec.cmd.Environment,
			Captured:    execErr.exec.cmd.Captured,
			Secrets:     execErr.exec.cmd.Secrets,
		},
		hostAddr: execErr.exec.hostAddr,
		hostName: execErr.exec.hostName,
		verbose:  p.Verbose,
	}

	ec = p.pickCmdExecutor(ec.cmd, ec, "localhost", ec.hostName) // pick executor for local command
	tmpl := ec.templater()
	tmpl.err = errors.New(p.shellInert(execErr.Error()))
	ec.cmd.Script, ec.filledBy = tmpl.applyScript(ec.cmd.Script), tmpl
	if _, err = ec.Script(ctx); err != nil {
		log.Printf("[WARN] can't run on-error command for %q, %q: %v", ec.cmd.Name, ec.cmd.Script, err)
	}
}

var shellActiveRe = regexp.MustCompile(`[^\p{L}\p{M}\p{N} _.,:/@%+=-]`)

// shellInert replaces quotes and everything else a shell could act on with spaces, so error text, partly
// coming from the remote host, can't run commands whatever quoting the on_error command has around it.
// Unquoted text still splits into words, and a word starting with a dash is an option.
func (p *Process) shellInert(s string) string { return shellActiveRe.ReplaceAllString(s, " ") }

// tempDir returns the directory for temporary files of the command, empty for the default one.
// ssh_temp of the playbook is a remote directory, so local commands don't get it.
func (p *Process) tempDir(cmd config.Cmd) string {
	if p.SSHTempDir != "" || p.Local || cmd.Options.Local {
		return p.SSHTempDir
	}
	return cmd.SSHTempDir
}

func (p *Process) anyRemoteCommand(tsk *config.Task) bool {
	for _, cmd := range tsk.Commands {
		if !cmd.Options.Local {
			return true
		}
	}
	return false
}

func (p *Process) infoMessage(cmd config.Cmd, hostAddr, hostName string) string {
	infoMsg := fmt.Sprintf("run command %q on host %q (%s)", cmd.Name, hostAddr, hostName)
	if hostName == "" {
		infoMsg = fmt.Sprintf("run command %q on host %q", cmd.Name, hostAddr)
	}
	if cmd.Options.Local {
		infoMsg = fmt.Sprintf("run command %q on local host", cmd.Name)
	}
	return infoMsg
}

// updateVars sets variables from command output to all commands environment in the same task.
func (p *Process) updateVars(vars map[string]string, cmd config.Cmd, tsk *config.Task) {
	if len(vars) == 0 {
		return
	}

	log.Printf("[DEBUG] set %d variables from command %q: %+v", len(vars), cmd.Name, vars)
	for k, v := range vars {
		for i := range tsk.Commands {
			tsk.Commands[i].SetCaptured(k, v)
		}
	}
}

// shouldRunCmd checks if the command should be executed on the host. If the command has no restrictions
// (onlyOn field), it will be executed on all hosts. If the command has restrictions, it will be executed
// only on the hosts that match the restrictions.
// The onlyOn field can contain hostnames or IP addresses. An entry starting with "!" excludes the host;
// an entry without "!" includes it. Comparison is against the host name, the full host:port address, and
// the bare host part of that address, so a bare address entry (e.g. "1.2.3.4") matches a "1.2.3.4:22" host.
// If the onlyOn field is empty, the command runs on all hosts. If it contains only exclusions (all entries
// start with "!"), every host not explicitly excluded runs the command; if it contains any inclusion, only
// hosts matching an inclusion (and not an exclusion) run it.
// It also checks if the command is in the 'only' or 'skip' list, and considers the 'NoAuto' option.
func (p *Process) shouldRunCmd(cmd config.Cmd, hostName, hostAddr string) bool {

	if len(p.Only) > 0 && !stringutils.Contains(cmd.Name, p.Only) {
		log.Printf("[DEBUG] skip command %q, not in only list", cmd.Name)
		return false
	}
	if len(p.Skip) > 0 && stringutils.Contains(cmd.Name, p.Skip) {
		log.Printf("[DEBUG] skip command %q, in skip list", cmd.Name)
		return false
	}
	if cmd.Options.NoAuto && (len(p.Only) == 0 || !stringutils.Contains(cmd.Name, p.Only)) {
		log.Printf("[DEBUG] skip command %q, has noauto option", cmd.Name)
		return false
	}

	if len(cmd.Options.OnlyOn) == 0 {
		return true
	}

	// hostAddr may be in host:port form, compare on the bare host part as well
	bareAddr := hostAddr
	if h, _, err := net.SplitHostPort(hostAddr); err == nil {
		bareAddr = h
	}
	matches := func(host string) bool {
		return hostName == host || hostAddr == host || bareAddr == host
	}

	// scan the whole list so an exclusion wins even if an inclusion also matches, regardless of order
	hasInclusions, included := false, false
	for _, host := range cmd.Options.OnlyOn {
		if strings.HasPrefix(host, "!") { // exclude host
			if matches(host[1:]) {
				log.Printf("[DEBUG] skip command %q, excluded host %q", cmd.Name, host[1:])
				return false
			}
			continue
		}
		hasInclusions = true
		if matches(host) { // include host
			included = true
		}
	}

	// exclusion-only list allows all hosts which are not explicitly excluded
	if !hasInclusions || included {
		return true
	}

	log.Printf("[DEBUG] skip command %q, not in only_on list", cmd.Name)
	return false
}
