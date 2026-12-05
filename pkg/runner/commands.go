package runner

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"math"
	mr "math/rand"
	"net"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/umputun/spot/pkg/config"
	"github.com/umputun/spot/pkg/executor"
)

// setVarPrefix marks a line the script emits to hand a variable back to the runner.
const setVarPrefix = "setvar "

// isSetVarLine reports whether a script output line carries such a variable. It is both the
// executor's line filter and the parse loop's guard, so the two cannot drift apart.
func isSetVarLine(line string) bool { return strings.HasPrefix(line, setVarPrefix) }

// discardOutput is the run options for call sites that ignore the returned lines. Output still
// reaches the log in full; nothing is retained, so a command printing a large log costs no memory.
// Safe to share: the predicate is pure and the value is never mutated.
var discardOutput = &executor.RunOpts{KeepLine: func(string) bool { return false }}

// execCmd is a single command execution on a target host. It prepares the command, executes it and returns details.
// All commands directly correspond to the config.Cmd commands.
type execCmd struct {
	cmd       config.Cmd
	hostAddr  string
	hostName  string
	tsk       *config.Task
	exec      executor.Interface
	verbose   bool
	verbose2  bool
	sshShell  string
	sshTmpDir string
	onExit    string
	dry       bool
	secret    func(key string) (string, error)
	writer    privateWriter // nil without a connection
}

type execCmdResp struct {
	details    string
	verbose    string
	vars       map[string]string
	onExit     execCmd
	registered map[string]string
}

type execCmdErr struct {
	err  error
	exec execCmd
}

func (e execCmdErr) Error() string { return e.err.Error() }

const tmpRemoteDirPrefix = "/tmp/.spot-" // this is a directory on remote host to store temporary files

// Script executes a script command on a target host. It can be a single line or multiline script,
// this part is translated by the prepScript function.
// If sudo option is set, it will execute the script with sudo. Output lines "setvar foo=bar" are returned as
// a map for the names the script exports or registers, other names are ignored.
func (ec *execCmd) Script(ctx context.Context) (resp execCmdResp, err error) {
	cond, err := ec.checkCondition(ctx)
	if err != nil {
		return resp, err
	}
	if !cond {
		resp.details = fmt.Sprintf(" {skip: %s}", ec.cmd.Name)
		return resp, nil
	}

	// pre-process register variable names with template substitution
	// this enables dynamic register variable names in the script
	tmpl := templater{
		hostAddr: ec.hostAddr,
		hostName: ec.hostName,
		task:     ec.tsk,
		command:  ec.cmd.Name,
		env:      ec.cmd.Environment,
	}

	// create a copy of the command with processed register variable names
	cmdCopy := ec.cmd
	processedRegister := make([]string, 0, len(ec.cmd.Register))
	for _, regVar := range ec.cmd.Register {
		processed := tmpl.apply(regVar)
		processedRegister = append(processedRegister, processed)
	}
	cmdCopy.Register = processedRegister
	ecCopy := *ec
	ecCopy.cmd = cmdCopy

	single, multiRdr := ec.cmd.GetScript()
	c, scr, teardown, err := ec.prepScript(ctx, single, multiRdr)
	if err != nil {
		return resp, &execCmdErr{err: fmt.Errorf("can't prepare script on %s: %w", ec.hostAddr, err), exec: *ec}
	}
	defer func() {
		if teardown == nil {
			return
		}
		if tErr := teardown(); tErr != nil {
			log.Printf("[WARN] can't teardown script on %s: %v", ec.hostAddr, tErr)
			if err == nil { // if there is no error yet, set teardown error
				err = ec.error(tErr)
			}
		}
	}()
	resp.details = fmt.Sprintf(" {script: %s}", c)
	if ec.cmd.Options.Sudo {
		resp.details = fmt.Sprintf(" {script: %s, sudo: true}", c)
		c = ec.wrapWithSudo(c) // both forms prepScript returns already start with "<shell> -c"
	}
	resp.verbose = scr

	out, err := ec.exec.Run(ctx, c, &executor.RunOpts{KeepLine: isSetVarLine})
	if err != nil {
		return resp, ec.errorFmt("can't run script on %s: %w", ec.hostAddr, err)
	}

	// collect setvar output to vars and latter it will be set to the environment. This is needed for the next commands.
	// setenv output is in the format of "setenv foo=bar" and it is appended to the output by the script itself.
	// this part done inside exec.scriptFile function.
	resp.vars = make(map[string]string)       // all variables set by the script, used for the next commands in the same task
	resp.registered = make(map[string]string) // only variables that are registered used for the next tasks too
	// the output may carry setvar lines from any text the script prints, so only declared names are accepted
	declared := make(map[string]bool)
	for _, name := range slices.Concat(ec.cmd.ExportedNames(), ec.cmd.Register) {
		declared[tmpl.apply(name)] = true // the script is templated as a whole, so it prints resolved names only
	}
	for _, line := range out {
		if !isSetVarLine(line) { // the executor already filtered, this keeps the loop correct on its own
			continue
		}
		// parse format: key=value or key:SQ=value for single-quoted values
		trimmed := strings.TrimPrefix(line, setVarPrefix)
		parts := strings.SplitN(trimmed, "=", 2)
		if len(parts) != 2 {
			continue
		}

		keyPart := strings.TrimSpace(parts[0])
		val := strings.TrimSpace(parts[1])

		// check if this was a single-quoted variable
		var key string
		var singleQuoted bool
		if strings.HasSuffix(keyPart, ":SQ") {
			key = keyPart[:len(keyPart)-3]
			singleQuoted = true
		} else {
			key = keyPart
			singleQuoted = false
		}

		if !declared[key] {
			log.Printf("[DEBUG] ignore undeclared variable %q in the output of %q", key, ec.cmd.Name)
			continue
		}

		// for single-quoted values, add a marker prefix
		if singleQuoted {
			val = "__SQ__:" + val
		}
		resp.vars[key] = val

		// use both original and processed register variables for matching
		for i, regVar := range ec.cmd.Register {
			processed := processedRegister[i]
			if key == regVar || key == processed {
				resp.registered[key] = val
				break
			}
		}
	}

	return resp, nil
}

// Copy uploads a single file or multiple files (if wildcard is used) to a target host.
// if sudo option is set, it will make a temporary directory and upload the files there,
// then move it to the final destination with sudo script execution.
func (ec *execCmd) Copy(ctx context.Context) (resp execCmdResp, err error) {
	tmpl := templater{hostAddr: ec.hostAddr, hostName: ec.hostName, task: ec.tsk, command: ec.cmd.Name, env: ec.cmd.Environment}

	src := tmpl.apply(ec.cmd.Copy.Source)
	dst := tmpl.apply(ec.cmd.Copy.Dest)

	// default to "push" if direction is not set (extra safety, config should set it)
	direction := ec.cmd.Copy.Direction
	if direction == "" {
		direction = "push"
	}

	// validate direction
	if direction != "push" && direction != "pull" {
		return resp, ec.errorFmt("invalid copy direction %q, must be 'push' or 'pull'", direction)
	}

	// check for invalid combinations
	if ec.cmd.Options.Local && direction == "pull" {
		return resp, ec.errorFmt("cannot use direction=pull with local execution")
	}

	// warn if chmod+x is used with pull
	if direction == "pull" && ec.cmd.Copy.ChmodX {
		log.Printf("[WARN] chmod+x ignored for download operations")
	}

	// handle download (pull) direction
	if direction == "pull" {
		return ec.copyPull(ctx, src, dst)
	}

	// handle upload (push) direction
	return ec.copyPush(ctx, src, dst)
}

// copyPush uploads files from local machine to remote host
func (ec *execCmd) copyPush(ctx context.Context, src, dst string) (resp execCmdResp, err error) {
	if !ec.cmd.Options.Sudo {
		// if sudo is not set, we can use the original destination and upload the file directly
		resp.details = fmt.Sprintf(" {copy: %s -> %s}", src, dst)
		opts := &executor.UpDownOpts{Mkdir: ec.cmd.Copy.Mkdir, Force: ec.cmd.Copy.Force, Exclude: ec.cmd.Copy.Exclude, IntoDir: true}
		if err := ec.exec.Upload(ctx, src, dst, opts); err != nil {
			return resp, ec.errorFmt("can't copy file to %s: %w", ec.hostAddr, err)
		}
		if ec.cmd.Copy.ChmodX {
			if err := ec.chmodCopied(ctx, src, dst); err != nil {
				return resp, err
			}
			resp.details = fmt.Sprintf(" {copy: %s -> %s, chmod: +x}", src, dst)
		}
		return resp, nil
	}

	// if sudo is set, we need to upload the file to a temporary directory and move it to the final destination
	tmpRemoteDir := ec.uniqueTmp(tmpRemoteDirPrefix)
	resp.details = fmt.Sprintf(" {copy: %s -> %s, sudo: true}", src, dst)
	// not using filepath.Join because we want to keep the linux slash, see https://github.com/umputun/spot/issues/144
	tmpDest := tmpRemoteDir + "/" + filepath.Base(dst)
	mvSrc := tmpDest
	isGlob := strings.ContainsAny(src, "*?[") // the same patterns Upload expands with filepath.Glob
	if matches, e := filepath.Glob(src); isGlob && e == nil && len(matches) == 1 {
		// upload writes a single match as a plain file, so mv gets it under its own name, like cp would.
		// the name comes from the local disk, so it is quoted before the remote shell reads it
		tmpDest = tmpRemoteDir + "/" + filepath.Base(matches[0])
		mvSrc = "'" + singleQuoted(tmpDest) + "'"
		isGlob = false
	}

	// upload to a temporary directory with mkdir
	err = ec.exec.Upload(ctx, src, tmpDest, &executor.UpDownOpts{Mkdir: true, Force: true, Exclude: ec.cmd.Copy.Exclude})
	if err != nil {
		return resp, ec.errorFmt("can't copy file to %s: %w", ec.hostAddr, err)
	}
	defer func() {
		// remove temporary directory we created under /tmp/.spot-<rand>
		if e := ec.exec.Delete(ctx, tmpRemoteDir, &executor.DeleteOpts{Recursive: true}); e != nil {
			log.Printf("[WARN] can't remove temporary directory %q on %s: %v", tmpRemoteDir, ec.hostAddr, e)
		}
	}()

	if ec.cmd.Copy.ChmodX {
		// chmod the staged files, not dst: dst may be the directory they land in, and mv keeps their mode
		chmodCmd := fmt.Sprintf("chmod -R +x '%s'", singleQuoted(tmpDest))
		if _, err := ec.exec.Run(ctx, chmodCmd, discardOutput); err != nil {
			return resp, ec.errorFmt("can't chmod +x file on %s: %w", ec.hostAddr, err)
		}
	}

	mvCmd := fmt.Sprintf("mv -f %s %s", mvSrc, dst) // move a single file
	if isGlob && !strings.HasSuffix(tmpDest, "/") {
		// a shell * would skip the dotfiles the glob matched, so find passes every staged file; sh -c puts dst
		// last without relying on GNU mv -t. busybox find reports only the last -exec + batch, so rmdir is
		// what fails the copy when any file was left unmoved
		mvCmd = fmt.Sprintf("mkdir -p %s\nfind '%s' -mindepth 1 -maxdepth 1 -exec sh -c 'mv -f -- \"$@\" \"$0\"' %s '{}' +\nrmdir '%s'",
			dst, singleQuoted(tmpDest), dst, singleQuoted(tmpDest))
	}
	if ec.cmd.Copy.Mkdir {
		mvCmd = fmt.Sprintf("mkdir -p %s\n%s", filepath.Dir(dst), mvCmd) // create directory before moving
	}

	c, _, _, err := ec.prepScript(ctx, mvCmd, nil)
	if err != nil {
		return resp, ec.errorFmt("can't prepare sudo moving command on %s: %w", ec.hostAddr, err)
	}

	// run move command with sudo
	for line := range strings.SplitSeq(c, "\n") {
		sudoMove := ec.wrapWithSudo(line)
		if _, err := ec.exec.Run(ctx, sudoMove, discardOutput); err != nil {
			return resp, ec.errorFmt("can't move file to %s: %w", ec.hostAddr, err)
		}
	}
	if ec.cmd.Copy.ChmodX {
		resp.details = fmt.Sprintf(" {copy: %s -> %s, sudo: true, chmod: +x}", src, dst)
	}

	return resp, nil
}

// copyPull downloads files from remote host to local machine
func (ec *execCmd) copyPull(ctx context.Context, src, dst string) (resp execCmdResp, err error) {
	if !ec.cmd.Options.Sudo {
		// direct download without sudo
		resp.details = fmt.Sprintf(" {copy: %s <- %s, direction: pull}", dst, src)
		opts := &executor.UpDownOpts{
			Mkdir:   ec.cmd.Copy.Mkdir,
			Force:   ec.cmd.Copy.Force,
			Exclude: ec.cmd.Copy.Exclude,
		}
		if err := ec.exec.Download(ctx, src, dst, opts); err != nil {
			return resp, ec.errorFmt("can't download file from %s: %w", ec.hostAddr, err)
		}
		return resp, nil
	}

	// sudo handling for download - copy to temp on remote with sudo, then download
	// the shell or the glob matching in download reads these characters, so it would find nothing and not fail
	if strings.ContainsAny(ec.sshTmpDir, "[\\$`\n\r") {
		return resp, ec.errorFmt("can't download with sudo from %s, temporary directory %q has [, \\, $, ` or a line break in it",
			ec.hostAddr, ec.sshTmpDir)
	}
	tmpRemoteDir := ec.uniqueTmp("/tmp/.spot-download-")
	resp.details = fmt.Sprintf(" {copy: %s <- %s, direction: pull, sudo: true}", dst, src)

	// the directory belongs to the ssh user and is closed to everyone else, so the files made readable
	// for the download inside it stay private. mkdir without -p fails on an existing directory
	mkdirCmd := fmt.Sprintf("mkdir -p %q && mkdir -m 700 %q", path.Dir(tmpRemoteDir), tmpRemoteDir)
	if _, err := ec.exec.Run(ctx, mkdirCmd, discardOutput); err != nil {
		return resp, ec.errorFmt("can't create temporary directory on %s: %w", ec.hostAddr, err)
	}
	// cleanup function to remove temp directory on remote
	defer func() {
		cleanCmd := ec.wrapWithSudo(fmt.Sprintf("rm -rf %q", tmpRemoteDir))
		if _, e := ec.exec.Run(ctx, cleanCmd, discardOutput); e != nil {
			log.Printf("[WARN] can't remove temporary directory %q on %s: %v", tmpRemoteDir, ec.hostAddr, e)
		}
	}()

	// check if source contains glob pattern
	hasGlob := strings.ContainsAny(src, "*?[")

	var cpCmd string
	var downloadSrc string

	if hasGlob {
		// for glob patterns: don't quote source to allow shell expansion, copy all to temp dir
		// the destination should be just the directory, not include the glob pattern
		// use -L to dereference symlinks - relative symlinks become dangling when copied to /tmp
		// the recursive chmod also opens the directory itself, so its mode is set back
		cpCmd = fmt.Sprintf("cp -rL %s %q && chmod -R +r %q && chmod 700 %q",
			src, tmpRemoteDir, tmpRemoteDir, tmpRemoteDir)
		// download entire temp directory content
		// not using path.Join to keep the linux slash
		downloadSrc = tmpRemoteDir + "/*"
	} else {
		// for single files: quote everything (existing behavior)
		// not using filepath.Join to keep the linux slash
		// use -L to dereference symlinks - relative symlinks become dangling when copied to /tmp
		tmpSrc := tmpRemoteDir + "/" + filepath.Base(src)
		cpCmd = fmt.Sprintf("cp -rL %q %q && chmod -R +r %q", src, tmpSrc, tmpSrc)
		downloadSrc = tmpSrc
	}

	// run copy with sudo on remote - this wraps the entire command sequence
	sudoCmd := ec.wrapWithSudo(fmt.Sprintf("%s -c %q", ec.shell(), cpCmd))
	if _, err := ec.exec.Run(ctx, sudoCmd, discardOutput); err != nil {
		return resp, ec.errorFmt("can't prepare file for download with sudo on %s: %w", ec.hostAddr, err)
	}

	// download from temp location (no sudo needed now)
	opts := &executor.UpDownOpts{
		Mkdir:   ec.cmd.Copy.Mkdir,
		Force:   ec.cmd.Copy.Force,
		Exclude: ec.cmd.Copy.Exclude,
	}
	if err := ec.exec.Download(ctx, downloadSrc, dst, opts); err != nil {
		return resp, ec.errorFmt("can't download file from %s: %w", ec.hostAddr, err)
	}

	return resp, nil
}

// Mcopy uploads or downloads multiple files to/from a target host. It calls copy function for each file.
func (ec *execCmd) Mcopy(ctx context.Context) (resp execCmdResp, err error) {
	msgs := []string{}
	tmpl := templater{hostAddr: ec.hostAddr, hostName: ec.hostName, task: ec.tsk, command: ec.cmd.Name, env: ec.cmd.Environment}
	for _, c := range ec.cmd.MCopy {
		src := tmpl.apply(c.Source)
		dst := tmpl.apply(c.Dest)
		arrow := "->"
		if c.Direction == "pull" {
			arrow = "<-"
		}
		msgs = append(msgs, fmt.Sprintf("%s %s %s", src, arrow, dst))
		ecSingle := ec
		ecSingle.cmd.Copy = config.CopyInternal{Source: src, Dest: dst, Direction: c.Direction, Mkdir: c.Mkdir,
			Force: c.Force, ChmodX: c.ChmodX, Exclude: c.Exclude}
		if _, err := ecSingle.Copy(ctx); err != nil {
			return resp, ec.errorFmt("can't copy file to %s: %w", ec.hostAddr, err)
		}
	}
	resp.details = fmt.Sprintf(" {copy: %s}", strings.Join(msgs, ", "))
	return resp, nil
}

// Sync synchronizes files from a source to a destination on a target host.
func (ec *execCmd) Sync(ctx context.Context) (resp execCmdResp, err error) {
	tmpl := templater{hostAddr: ec.hostAddr, hostName: ec.hostName, task: ec.tsk, command: ec.cmd.Name, env: ec.cmd.Environment}
	src := tmpl.apply(ec.cmd.Sync.Source)
	dst := tmpl.apply(ec.cmd.Sync.Dest)
	resp.details = fmt.Sprintf(" {sync: %s -> %s}", src, dst)
	opts := &executor.SyncOpts{Delete: ec.cmd.Sync.Delete, Exclude: ec.cmd.Sync.Exclude}
	if _, err := ec.exec.Sync(ctx, src, dst, opts); err != nil {
		return resp, ec.errorFmt("can't sync files on %s: %w", ec.hostAddr, err)
	}
	return resp, nil
}

// Msync synchronizes multiple locations from a source to a destination on a target host.
func (ec *execCmd) Msync(ctx context.Context) (resp execCmdResp, err error) {
	msgs := []string{}
	tmpl := templater{hostAddr: ec.hostAddr, hostName: ec.hostName, task: ec.tsk, command: ec.cmd.Name, env: ec.cmd.Environment}
	for _, c := range ec.cmd.MSync {
		src := tmpl.apply(c.Source)
		dst := tmpl.apply(c.Dest)
		msgs = append(msgs, fmt.Sprintf("%s -> %s", src, dst))
		ecSingle := ec
		ecSingle.cmd.Sync = config.SyncInternal{Source: src, Dest: dst, Exclude: c.Exclude, Delete: c.Delete}
		if _, err := ecSingle.Sync(ctx); err != nil {
			return resp, ec.errorFmt("can't sync %s to %s %s: %w", src, ec.hostAddr, dst, err)
		}
	}
	resp.details = fmt.Sprintf(" {sync: %s}", strings.Join(msgs, ", "))
	return resp, nil
}

// checkDeleteExclude validates the exclude option against the other delete flags for the given location.
// Exclude requires a recursive delete (it filters directory contents) and cannot be combined with sudo,
// as sudo deletion runs a plain rm that cannot apply exclusion patterns. Returns an error naming the
// offending location, or nil if the combination is valid.
func (ec *execCmd) checkDeleteExclude(loc string, del config.DeleteInternal) error {
	if len(del.Exclude) == 0 {
		return nil
	}
	if !del.Recursive {
		return ec.errorFmt("delete with exclude requires recursive delete (recur: true) for %q", loc)
	}
	if ec.cmd.Options.Sudo {
		return ec.errorFmt("delete with exclude is not supported with sudo for %q", loc)
	}
	return nil
}

// Delete deletes files on a target host. If sudo option is set, it will execute a sudo rm commands.
func (ec *execCmd) Delete(ctx context.Context) (resp execCmdResp, err error) {
	tmpl := templater{hostAddr: ec.hostAddr, hostName: ec.hostName, task: ec.tsk, command: ec.cmd.Name, env: ec.cmd.Environment}
	loc := tmpl.apply(ec.cmd.Delete.Location)

	if e := ec.checkDeleteExclude(loc, ec.cmd.Delete); e != nil {
		return resp, e
	}

	if !ec.cmd.Options.Sudo {
		// if sudo is not set, we can delete the file directly
		opts := &executor.DeleteOpts{Recursive: ec.cmd.Delete.Recursive, Exclude: ec.cmd.Delete.Exclude}
		if err := ec.exec.Delete(ctx, loc, opts); err != nil {
			return resp, ec.errorFmt("can't delete files on %s: %w", ec.hostAddr, err)
		}
		resp.details = fmt.Sprintf(" {delete: %s, recursive: %v}", loc, ec.cmd.Delete.Recursive)
	}

	if ec.cmd.Options.Sudo {
		// if sudo is set, we need to delete the file using sudo by ssh-ing into the host and running the command
		cmd := fmt.Sprintf("rm -f %s", loc)
		if ec.cmd.Delete.Recursive {
			cmd = fmt.Sprintf("rm -rf %s", loc)
		}
		cmd = ec.wrapWithSudo(cmd)
		if _, err := ec.exec.Run(ctx, cmd, discardOutput); err != nil {
			return resp, ec.errorFmt("can't delete file(s) on %s: %w", ec.hostAddr, err)
		}
		resp.details = fmt.Sprintf(" {delete: %s, recursive: %v, sudo: true}", loc, ec.cmd.Delete.Recursive)
	}

	return resp, nil
}

// MDelete deletes multiple locations on a target host.
func (ec *execCmd) MDelete(ctx context.Context) (resp execCmdResp, err error) {
	msgs := []string{}
	tmpl := templater{hostAddr: ec.hostAddr, hostName: ec.hostName, task: ec.tsk, command: ec.cmd.Name, env: ec.cmd.Environment}

	// validate all locations upfront, before any of them is deleted
	for _, c := range ec.cmd.MDelete {
		if e := ec.checkDeleteExclude(tmpl.apply(c.Location), c); e != nil {
			return resp, e
		}
	}

	for _, c := range ec.cmd.MDelete {
		loc := tmpl.apply(c.Location)
		ecSingle := ec
		ecSingle.cmd.Delete = config.DeleteInternal{Location: loc, Recursive: c.Recursive, Exclude: c.Exclude}
		if _, err := ecSingle.Delete(ctx); err != nil {
			return resp, ec.errorFmt("can't delete %s on %s: %w", loc, ec.hostAddr, err)
		}
		msgs = append(msgs, loc)
	}
	resp.details = fmt.Sprintf(" {delete: %s}", strings.Join(msgs, ", "))
	return resp, nil
}

// Wait waits for a command to complete on a target hostAddr. It runs the command in a loop with a check duration
// until the command succeeds or the timeout is exceeded.
func (ec *execCmd) Wait(ctx context.Context) (resp execCmdResp, err error) {
	single, multiRdr := ec.cmd.GetWait()
	c, script, teardown, err := ec.prepScript(ctx, single, multiRdr)
	if err != nil {
		return resp, ec.errorFmt("can't prepare script on %s: %w", ec.hostAddr, err)
	}
	defer func() {
		if teardown == nil {
			return
		}
		if tErr := teardown(); tErr != nil {
			log.Printf("[WARN] can't teardown script on %s: %v", ec.hostAddr, tErr)
			if err == nil { // don't overwrite the primary error with teardown error
				err = ec.error(tErr)
			}
		}
	}()

	timeout, duration := ec.cmd.Wait.Timeout, ec.cmd.Wait.CheckDuration
	if duration == 0 {
		duration = 5 * time.Second // default check duration if not set
	}
	if timeout == 0 {
		timeout = time.Hour * 24 // default timeout if not set, wait practically forever
	}

	resp.details = fmt.Sprintf(" {wait: %s, timeout: %v, duration: %v}",
		c, timeout.Truncate(100*time.Millisecond), duration.Truncate(100*time.Millisecond))

	waitCmd := c // single line wait already has sh -c
	if single == "" {
		waitCmd = fmt.Sprintf("%s -c %q", ec.shell(), c) // run wait script in a shell
	}
	if ec.cmd.Options.Sudo {
		resp.details = fmt.Sprintf(" {wait: %s, timeout: %v, duration: %v, sudo: true}",
			c, timeout.Truncate(100*time.Millisecond), duration.Truncate(100*time.Millisecond))
		waitCmd = ec.wrapWithSudo(waitCmd) // add sudo if needed
	}
	resp.verbose = script

	checkTk := time.NewTicker(duration)
	defer checkTk.Stop()
	timeoutTk := time.NewTicker(timeout)
	defer timeoutTk.Stop()

	for {
		select {
		case <-ctx.Done():
			return resp, ctx.Err()
		case <-timeoutTk.C:
			return resp, ec.errorFmt("timeout exceeded")
		case <-checkTk.C:
			if _, err := ec.exec.Run(ctx, waitCmd, discardOutput); err == nil {
				return resp, nil // command succeeded
			}
		}
	}
}

// Echo prints a message. It enforces the echo command to start with "echo " and adds sudo if needed.
// It returns the result of the echo command as details string.
func (ec *execCmd) Echo(ctx context.Context) (resp execCmdResp, err error) {
	// check the condition if it exists
	cond, err := ec.checkCondition(ctx)
	if err != nil {
		return resp, err
	}
	if !cond {
		resp.details = fmt.Sprintf(" {skip: %s}", ec.cmd.Name)
		return resp, nil
	}

	// only proceed with echo if there was no condition or condition passed
	tmpl := templater{hostAddr: ec.hostAddr, hostName: ec.hostName, task: ec.tsk, command: ec.cmd.Name, env: ec.cmd.Environment}
	echoCmd := tmpl.apply(ec.cmd.Echo)
	if !strings.HasPrefix(echoCmd, "echo ") {
		echoCmd = fmt.Sprintf("echo %q", echoCmd)
	}
	if ec.cmd.Options.Sudo {
		echoCmd = ec.wrapWithSudo(fmt.Sprintf("%s -c '%s'", ec.shell(), echoCmd))
	}
	// empty lines carry nothing for the report and would show up as empty segments, so they are
	// dropped before the executor retains them
	keepPrinted := func(line string) bool { return line != "" }
	out, err := ec.exec.Run(ctx, echoCmd, &executor.RunOpts{KeepLine: keepPrinted})
	if err != nil {
		return resp, ec.errorFmt("can't run echo command on %s: %w", ec.hostAddr, err)
	}
	resp.details = fmt.Sprintf(" {echo: %s}", strings.Join(out, "; "))
	return resp, nil
}

// singleQuoted escapes s for use inside a single-quoted shell string. quotes and backslashes
// are written outside the quotes, as fish treats \\ and \' as escapes even inside them.
func singleQuoted(s string) string {
	return strings.NewReplacer(`'`, `'\''`, `\`, `'\\'`).Replace(s)
}

// Line modifies file content by operating on lines that match a regex pattern.
// It supports three operations: delete lines, replace lines, or append a line if pattern not found.
func (ec *execCmd) Line(ctx context.Context) (resp execCmdResp, err error) {
	// check the condition if it exists
	cond, err := ec.checkCondition(ctx)
	if err != nil {
		return resp, err
	}
	if !cond {
		resp.details = fmt.Sprintf(" {skip: %s}", ec.cmd.Name)
		return resp, nil
	}

	// apply templating to all fields
	tmpl := templater{
		hostAddr: ec.hostAddr,
		hostName: ec.hostName,
		task:     ec.tsk,
		command:  ec.cmd.Name,
		env:      ec.cmd.Environment,
	}
	file := tmpl.apply(ec.cmd.Line.File)
	match := tmpl.apply(ec.cmd.Line.Match)

	// replace and append are literal text, so a single-quoted value keeps its "$" as is;
	// match and file are regex and path, where "\$" is the right spelling
	literalEnv := make(map[string]string, len(ec.cmd.Environment))
	for k, v := range ec.cmd.Environment {
		literalEnv[k] = strings.TrimPrefix(v, "__SQ__:")
	}
	literalTmpl := tmpl
	literalTmpl.env = literalEnv
	replace := literalTmpl.apply(ec.cmd.Line.Replace)
	appendLine := literalTmpl.apply(ec.cmd.Line.Append)

	// determine the operation and build the command
	var operation string
	var operationCmd string

	switch {
	case ec.cmd.Line.Delete:
		operation = "delete"
		// use sed to delete lines matching the pattern
		operationCmd = fmt.Sprintf("sed -i '\\|%s|d' %s", singleQuoted(match), file)

	case replace != "":
		operation = "replace"
		// use sed to replace the whole line matching the pattern. an anchored match
		// keeps its anchor, so "^PORT=" doesn't also replace "DB_PORT=..."
		sedMatch := match
		if !strings.HasPrefix(sedMatch, "^") {
			sedMatch = "^.*" + sedMatch
		}
		// a "$" after an odd run of backslashes is escaped and matches a literal dollar
		body := strings.TrimSuffix(sedMatch, "$")
		if body == sedMatch || (len(body)-len(strings.TrimRight(body, `\`)))%2 == 1 {
			sedMatch += ".*$"
		}
		// the replacement is literal text: escape what sed treats specially, then the quote
		sedReplace := strings.NewReplacer(`\`, `\\`, "&", `\&`, "|", `\|`).Replace(replace)
		operationCmd = fmt.Sprintf("sed -i 's|%s|%s|' %s", singleQuoted(sedMatch), singleQuoted(sedReplace), file)

	case appendLine != "":
		operation = "append"
		// first check if the pattern exists in the file
		checkCmd := fmt.Sprintf("grep -q -e '%s' %s", singleQuoted(match), file)
		checkCmd = ec.wrapWithSudo(checkCmd)
		if _, err := ec.exec.Run(ctx, checkCmd, discardOutput); err == nil {
			// pattern found, skip
			resp.details = fmt.Sprintf(" {line: %s, match: %s, skip: pattern found}", file, match)
			return resp, nil
		}
		// pattern not found, append the line using tee -a for proper sudo support
		noEOL, err := ec.missingFinalNewline(ctx, file)
		if err != nil {
			return resp, ec.errorFmt("can't read the last byte of %s on %s: %w", file, ec.hostAddr, err)
		}
		sep := ""
		if noEOL {
			sep = `\n`
		}
		if ec.cmd.Options.Sudo {
			operationCmd = fmt.Sprintf("printf '%s%%s\\n' '%s' | sudo tee -a %s > /dev/null", sep, singleQuoted(appendLine), file)
		} else {
			operationCmd = fmt.Sprintf("printf '%s%%s\\n' '%s' | tee -a %s > /dev/null", sep, singleQuoted(appendLine), file)
		}

	default:
		return resp, ec.errorFmt("invalid line command configuration: no operation specified")
	}

	// handle sudo if needed (append operation handles sudo internally)
	if operation != "append" {
		operationCmd = ec.wrapWithSudo(operationCmd)
	}

	// execute the operation
	_, err = ec.exec.Run(ctx, operationCmd, discardOutput)
	if err != nil {
		return resp, ec.errorFmt("can't execute line %s on %s: %w", operation, ec.hostAddr, err)
	}

	resp.details = fmt.Sprintf(" {line: %s, %s: %s}", file, operation, match)
	return resp, nil
}

// SecretsFile installs an env file with values from the secrets provider on a target host. Nothing is
// read before the host is known to be verified and the condition passed, and nothing is read on a dry run.
func (ec *execCmd) SecretsFile(ctx context.Context) (resp execCmdResp, err error) {
	dst, vars := ec.cmd.SecretsFile.Dest, ec.cmd.SecretsFile.Vars
	resp.details = fmt.Sprintf(" {secrets_file: %s, vars: %d}", dst, len(vars))
	if ec.dry {
		return resp, nil
	}
	if ec.writer == nil {
		return resp, ec.errorFmt("can't install secrets file %s, it needs a remote host", dst)
	}
	if !ec.writer.HostVerified() {
		return resp, ec.errorFmt("can't install secrets file %s on %s, it requires --known-hosts", dst, ec.hostAddr)
	}

	cond, err := ec.checkCondition(ctx)
	if err != nil {
		return resp, err
	}
	if !cond {
		resp.details = fmt.Sprintf(" {skip: %s}", ec.cmd.Name)
		return resp, nil
	}

	content, err := ec.cmd.SecretsFile.Render(func(key string) (string, error) {
		if e := ctx.Err(); e != nil {
			return "", e
		}
		return ec.secret(key)
	})
	if err != nil {
		return resp, ec.errorFmt("can't make secrets file %s for %s: %w", dst, ec.hostAddr, err)
	}
	if err = ec.writer.WritePrivateFile(ctx, dst, content); err != nil {
		return resp, ec.errorFmt("can't install secrets file on %s: %w", ec.hostAddr, err)
	}
	return resp, nil
}

// chmodCopied makes the files a copy wrote executable. it chmods them, not dst, because a single
// file may have gone into dst as a directory.
func (ec *execCmd) chmodCopied(ctx context.Context, src, dst string) error {
	out, err := ec.exec.Run(ctx, fmt.Sprintf("if [ -d %s ]; then echo dir; fi", dst), nil)
	if err != nil {
		return ec.errorFmt("can't check %s on %s: %w", dst, ec.hostAddr, err)
	}
	dstIsDir := len(out) > 0 && strings.TrimSpace(out[0]) == "dir"
	files, err := executor.UploadTargets(src, dst, dstIsDir, ec.cmd.Copy.Exclude)
	if err != nil {
		return ec.errorFmt("can't list copied files for %s: %w", ec.hostAddr, err)
	}
	if len(files) == 0 {
		return nil
	}
	if _, err := ec.exec.Run(ctx, "chmod +x "+strings.Join(files, " "), discardOutput); err != nil {
		return ec.errorFmt("can't chmod +x file on %s: %w", ec.hostAddr, err)
	}
	return nil
}

// missingFinalNewline reports whether file ends with a byte other than a newline. a missing,
// empty or unreadable file reports false. the shell counts the byte because line capture drops
// a trailing \r, and the C locale keeps tr from rejecting one byte of a multibyte character.
func (ec *execCmd) missingFinalNewline(ctx context.Context, file string) (bool, error) {
	cmd := ec.wrapWithSudo(fmt.Sprintf("tail -c 1 %s 2>/dev/null", file)) + ` | env LC_ALL=C tr -d '\n' | wc -c`
	out, err := ec.exec.Run(ctx, cmd, nil)
	if err != nil {
		return false, err
	}
	return len(out) > 0 && strings.TrimSpace(out[0]) == "1", nil
}

func (ec *execCmd) checkCondition(ctx context.Context) (bool, error) {
	if ec.cmd.Condition == "" {
		return true, nil // no condition, always allow
	}

	single, multiRdr, inverted := ec.cmd.GetCondition()
	c, _, teardown, err := ec.prepScript(ctx, single, multiRdr)
	if err != nil {
		return false, ec.errorFmt("can't prepare condition script on %s: %w", ec.hostAddr, err)
	}
	defer func() {
		if teardown == nil {
			return
		}
		if err = teardown(); err != nil {
			log.Printf("[WARN] can't teardown condition script on %s: %v", ec.hostAddr, err)
		}
	}()

	if ec.cmd.Options.Sudo { // command's sudo also applies to condition script
		if single == "" { // single line condition already has sh -c
			c = fmt.Sprintf("%s -c %q", ec.shell(), c)
		}
		c = ec.wrapWithSudo(c)
	}

	// run the condition command
	if _, err := ec.exec.Run(ctx, c, discardOutput); err != nil {
		log.Printf("[DEBUG] condition not passed on %s: %v", ec.hostAddr, err)
		if inverted {
			return true, nil // inverted condition failed, so we return true
		}
		return false, nil
	}

	// if condition passed
	if inverted {
		return false, nil // inverted condition passed, so we return false
	}
	return true, nil
}

// prepScript prepares a script for execution. Script can be either a single command or a multiline script.
// In case of a single command, it just applies templates to it. In case of a multiline script, it creates
// a temporary file with the script chmod as +x and uploads to remote host to /tmp.
// it also  returns a teardown function to remove the temporary file after the command execution.
func (ec *execCmd) prepScript(ctx context.Context, s string, r io.Reader) (cmd, scr string, teardown func() error, err error) {
	tmpl := templater{
		hostAddr: ec.hostAddr,
		hostName: ec.hostName,
		task:     ec.tsk,
		command:  ec.cmd.Name,
		env:      ec.cmd.Environment, // include environment variables for variable expansion
	}

	if s != "" { // single command, nothing to do just apply templates
		return tmpl.apply(s), "", nil, nil
	}

	// multiple commands, create a temporary script

	// read the script from the reader and apply templates
	var buf bytes.Buffer
	if _, err = io.Copy(&buf, r); err != nil {
		return "", "", nil, ec.errorFmt("can't read script: %w", err)
	}
	rdr := bytes.NewBuffer([]byte(tmpl.apply(buf.String())))

	// prepare scr(ipt) for reporting
	for l := range strings.SplitSeq(rdr.String(), "\n") {
		if strings.TrimSpace(l) == "" {
			continue
		}
		scr += fmt.Sprintf(" + %s\n", l)
	}

	// make a temporary file and copy the script to it
	tmp, err := os.CreateTemp("", "spot-script")
	if err != nil {
		return "", "", nil, ec.errorFmt("can't create temporary file: %w", err)
	}
	if _, err = io.Copy(tmp, rdr); err != nil {
		return "", "", nil, ec.errorFmt("can't copy script to temporary file: %w", err)
	}
	if err = tmp.Close(); err != nil {
		return "", "", nil, ec.errorFmt("can't close temporary file: %w", err)
	}
	defer func() {
		// remove local copy of the script after upload or in case of error
		if err := os.Remove(tmp.Name()); err != nil {
			log.Printf("[WARN] can't remove local temp script %s: %v", tmp.Name(), err)
		} else {
			log.Printf("[DEBUG] removed local temp script %s", tmp.Name())
		}
	}()
	// make the script executable locally, upload preserves the permissions
	if err = os.Chmod(tmp.Name(), 0o700); err != nil { // nolint
		return "", "", nil, ec.errorFmt("can't chmod temporary file: %w", err)
	}

	// get temp file name for remote hostAddr
	tmpRemoteDir := ec.uniqueTmp(tmpRemoteDirPrefix)
	// the direct join with unix separator is intentional, we want to preserve the slash regardless of the host's OS
	// see https://github.com/umputun/spot/issues/138
	dst := tmpRemoteDir + "/" + filepath.Base(tmp.Name()) // nolint
	scr = fmt.Sprintf("script: %s\n", dst) + scr

	// upload the script to the remote hostAddr
	if err = ec.exec.Upload(ctx, tmp.Name(), dst, &executor.UpDownOpts{Mkdir: true}); err != nil {
		return "", "", nil, ec.errorFmt("can't upload script to %s: %w", ec.hostAddr, err)
	}
	cmd = fmt.Sprintf("%s -c %s", ec.shell(), dst)

	teardown = func() error {
		log.Printf("[DEBUG] removed local temp script %s", tmp.Name())

		// remove the temp dir with the script from the remote hostAddr,
		// should be invoked by the caller after the command is executed
		if err := ec.exec.Delete(ctx, tmpRemoteDir, &executor.DeleteOpts{Recursive: true}); err != nil {
			return ec.errorFmt("can't remove temporary remote script %s (%s): %w", dst, ec.hostAddr, err)
		}
		return nil
	}

	return cmd, scr, teardown, nil
}

// templater is a helper struct to apply templates to a command
type templater struct {
	hostAddr string
	hostName string
	command  string
	env      map[string]string
	task     *config.Task
	err      error
}

// apply applies templates to a string to replace predefined vars placeholders with actual values
// it also applies the task environment variables to strings
func (tm *templater) apply(inp string) string {
	apply := func(inp, from, to string) string {
		// replace ${VAR} format - braces delimit the variable name
		res := strings.ReplaceAll(inp, fmt.Sprintf("${%s}", from), to)

		// replace $VAR format with word-boundary check to avoid matching prefixes
		// e.g., $SUBNET should not match inside $SUBNET_ID
		re := regexp.MustCompile(`\$` + regexp.QuoteMeta(from) + `(?:[^a-zA-Z0-9_]|$)`)
		res = re.ReplaceAllStringFunc(res, func(match string) string {
			suffix := match[len("$"+from):] // preserve trailing character (or empty if at end)
			return to + suffix
		})

		// replace {VAR} format - braces delimit the variable name
		res = strings.ReplaceAll(res, fmt.Sprintf("{%s}", from), to)
		return res
	}

	res := inp
	res = apply(res, "SPOT_REMOTE_HOST", tm.hostAddr)
	res = apply(res, "SPOT_REMOTE_NAME", tm.hostName)
	res = apply(res, "SPOT_COMMAND", tm.command)
	res = apply(res, "SPOT_REMOTE_USER", tm.task.User)
	res = apply(res, "SPOT_TASK", tm.task.Name)

	// split hostAddr to SPOT_REMOTE_ADDR and SPOT_REMOTE_PORT
	host, port, err := net.SplitHostPort(tm.hostAddr)
	if err == nil {
		res = apply(res, "SPOT_REMOTE_ADDR", host)
		res = apply(res, "SPOT_REMOTE_PORT", port)
	} else {
		res = apply(res, "SPOT_REMOTE_ADDR", tm.hostAddr)
		res = apply(res, "SPOT_REMOTE_PORT", "22") // set to default ssh port
	}

	if tm.err != nil {
		res = apply(res, "SPOT_ERROR", tm.err.Error())
	} else {
		res = apply(res, "SPOT_ERROR", "")
	}

	for k, v := range tm.env {
		actualValue := v
		// check if this value was originally single-quoted
		if strings.HasPrefix(v, "__SQ__:") {
			// remove the marker and escape dollar signs
			actualValue = v[7:] // skip "__SQ__:"
			// single quotes prevented expansion, so we need to escape $ to preserve literal values
			actualValue = strings.ReplaceAll(actualValue, "$", "\\$")
		}
		res = apply(res, k, actualValue)
	}

	return res
}

func (ec *execCmd) uniqueTmp(defaultPrefix string) string {
	prefix := defaultPrefix
	if ec.sshTmpDir != "" {
		_, last := path.Split(defaultPrefix) // get the last part of the path from default
		// not using filepath.Join to keep the linux slash
		prefix = path.Join(ec.sshTmpDir, last)
	}
	rndInt := func() int64 {
		var randomInt int64
		// try using the cryptographic random number generator
		err := binary.Read(rand.Reader, binary.BigEndian, &randomInt)
		if err == nil {
			return int64(math.Abs(float64(randomInt)))
		}
		// fallback to math/rand
		randomInt = mr.Int63() // nolint gosec // this used as fallback only
		return randomInt
	}
	return fmt.Sprintf("%s%d", prefix, rndInt())
}

func (ec *execCmd) error(err error) *execCmdErr {
	return &execCmdErr{err: err, exec: *ec}
}

func (ec *execCmd) errorFmt(format string, a ...any) *execCmdErr {
	return &execCmdErr{err: fmt.Errorf(format, a...), exec: *ec}
}

func (ec *execCmd) shell() string {
	if ec.sshShell == "" {
		return "/bin/sh"
	}
	if ec.cmd.Options.Local {
		if os.Getenv("SHELL") == "" {
			return "/bin/sh" // default to /bin/sh if SHELL env var is not set
		}
		return os.Getenv("SHELL") // local commands always use local sh
	}
	return ec.sshShell
}

// wrapWithSudo wraps a command with sudo, using password if available
func (ec *execCmd) wrapWithSudo(cmd string) string {
	if !ec.cmd.Options.Sudo {
		return cmd
	}

	if ec.cmd.Options.SudoPassword != "" && ec.cmd.Secrets != nil {
		password, ok := ec.cmd.Secrets[ec.cmd.Options.SudoPassword]
		if ok && password != "" {
			// escape single quotes in password to prevent shell injection
			// in bash, ' is escaped as '\'' inside single quotes
			escapedPassword := strings.ReplaceAll(password, "'", "'\\''")
			// use printf to pipe password to sudo -S
			// note: password will be briefly visible in process list on remote host
			return fmt.Sprintf("printf '%%s\\n' '%s' | sudo -S %s", escapedPassword, cmd)
		}
		if !ok {
			log.Printf("[WARN] sudo_password refers to missing secret key: %s", ec.cmd.Options.SudoPassword)
		}
	}

	// fallback to passwordless sudo
	return fmt.Sprintf("sudo %s", cmd)
}
