package runner

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"maps"
	"math"
	mr "math/rand"
	"net"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/umputun/spot/internal/shellquote"
	"github.com/umputun/spot/pkg/config"
	"github.com/umputun/spot/pkg/executor"
)

// setVarPrefix marks a line the script emits to hand a variable back to the runner.
const setVarPrefix = "setvar "

// sqMarker starts a variable's value that the script set in single quotes, so its "$" is literal.
const sqMarker = "__SQ__:"

// shellProtectedRe matches the parts of a path where a space is not a separator: an escaped character, a quoted
// string (with "\'" inside for fish) and a command substitution, which can hold another one and which fish writes
// without "$". an unquoted ${NAME:-a b} can split.
var shellProtectedRe = regexp.MustCompile(
	`\\.|'(?:\\'|[^'])*'|"(?:\\.|[^"\\])*"|\((?:[^()]|\([^()]*\))*\)|` + "`[^`]*`")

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
	filledBy  *templater    // filled in the variables of the script already, nil if nothing did
	passed    *bool         // the result of the condition, nil if it was not checked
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

	tmpl := ec.templater()

	for _, name := range slices.Concat(ec.cmd.Register, ec.cmd.ExportedNames()) {
		// the name goes into this script and the exports of the next commands as it is
		if resolved := tmpl.apply(name); resolved != name && !varNameRe.MatchString(resolved) {
			return resp, ec.errorFmt("can't set variable %q, invalid name %q", name, resolved)
		}
	}

	processedRegister := make([]string, 0, len(ec.cmd.Register))
	for _, regVar := range ec.cmd.Register {
		processed := tmpl.apply(regVar)
		processedRegister = append(processedRegister, processed)
	}

	render := tmpl.applyScript
	if ec.filledBy != nil {
		render = func(s string) string { return s }
	}
	single, multiRdr := ec.cmd.GetScript(tmpl.exports(), render)
	c, scr, teardown, err := ec.prepScript(ctx, tmpl, single, multiRdr)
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
		declared[tmpl.apply(name)] = true // setvar lines are templated with the script, so they have resolved names only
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
		val := strings.TrimSpace(strings.ReplaceAll(parts[1], "\x00", "")) // a command with a zero byte in it can't run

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

		if ec.cmd.Captured[key] { // the first captured value stays, in this task and in the next ones
			val = strings.TrimPrefix(ec.cmd.Environment[key], sqMarker)
		}

		// for single-quoted values, add a marker prefix
		if singleQuoted {
			val = sqMarker + val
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
	tmpl := ec.templater()

	return ec.copyFiles(ctx, tmpl.apply(ec.cmd.Copy.Source), tmpl.apply(ec.cmd.Copy.Dest))
}

// copyFiles runs the copy command with the variables in src and dst filled in already.
func (ec *execCmd) copyFiles(ctx context.Context, src, dst string) (resp execCmdResp, err error) {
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
	// an empty dst would put several matches at the filesystem root, since upload joins dst + "/" + name
	if dst == "" {
		return resp, ec.errorFmt("can't copy %s to %s: empty destination", src, ec.hostAddr)
	}
	if !ec.cmd.Options.Sudo {
		// if sudo is not set, we can use the original destination and upload the file directly
		resp.details = fmt.Sprintf(" {copy: %s -> %s}", src, dst)
		opts := &executor.UpDownOpts{Mkdir: ec.cmd.Copy.Mkdir, Force: ec.cmd.Copy.Force, Exclude: ec.cmd.Copy.Exclude,
			IntoDir: true, ChmodX: ec.cmd.Copy.ChmodX}
		if err := ec.exec.Upload(ctx, src, dst, opts); err != nil {
			return resp, ec.errorFmt("can't copy file to %s: %w", ec.hostAddr, err)
		}
		if ec.cmd.Copy.ChmodX {
			resp.details = fmt.Sprintf(" {copy: %s -> %s, chmod: +x}", src, dst)
		}
		return resp, nil
	}

	// dst goes unquoted into mv and mkdir, so the shell can expand ~ and variables in it. it would also split dst on
	// a space, and mv could report success with the files in another place
	if strings.ContainsAny(shellProtectedRe.ReplaceAllString(strings.TrimSpace(dst), ""), " \t\n") {
		return resp, ec.errorFmt("can't copy %s to %s with sudo: escape the space in destination %q with a backslash", src, ec.hostAddr, dst)
	}

	// if sudo is set, we need to upload the file to a temporary directory and move it to the final destination
	tmpRemoteDir := ec.uniqueTmp(tmpRemoteDirPrefix)
	resp.details = fmt.Sprintf(" {copy: %s -> %s, sudo: true}", src, dst)
	// not using filepath.Join because we want to keep the linux slash, see https://github.com/umputun/spot/issues/144
	tmpDest := tmpRemoteDir + "/files"        // a fixed name, as dst may end with "." or ".." or be the root
	isGlob := strings.ContainsAny(src, "*?[") // the same patterns Upload expands with filepath.Glob
	name := filepath.Base(src)
	if matches, e := filepath.Glob(src); e == nil && len(matches) == 1 { // glob also resolves a "\" escape on unix
		name = filepath.Base(matches[0])
		isGlob = false
	}
	if !isGlob {
		// a single file is staged under its own name, so mv puts it into dst when dst is a directory and renames
		// it otherwise, like cp would. the name comes from the local disk, so it is quoted for the remote shell
		tmpDest = tmpRemoteDir + "/" + name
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
		chmodCmd := fmt.Sprintf("chmod -R +x '%s'", shellquote.Single(tmpDest))
		if _, err := ec.exec.Run(ctx, chmodCmd, discardOutput); err != nil {
			return resp, ec.errorFmt("can't chmod +x file on %s: %w", ec.hostAddr, err)
		}
	}

	mvCmd := fmt.Sprintf("mv -f '%s' %s", shellquote.Single(tmpDest), dst)
	if isGlob {
		// a shell * would skip the dotfiles the glob matched, so find passes every staged file; sh -c puts dst
		// last without relying on GNU mv -t. busybox find reports only the last -exec + batch, so rmdir is
		// what fails the copy when any file was left unmoved
		mvCmd = fmt.Sprintf("mkdir -p %s\nfind '%s' -mindepth 1 -maxdepth 1 -exec sh -c 'mv -f -- \"$@\" \"$0\"' %s '{}' +\nrmdir '%s'",
			dst, shellquote.Single(tmpDest), dst, shellquote.Single(tmpDest))
	}
	if ec.cmd.Copy.Mkdir {
		mvCmd = fmt.Sprintf("mkdir -p %s\n%s", filepath.Dir(dst), mvCmd) // create directory before moving
	}

	// run move command with sudo
	for line := range strings.SplitSeq(mvCmd, "\n") {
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
	tmpl := ec.templater()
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
		if _, err := ecSingle.copyFiles(ctx, src, dst); err != nil {
			return resp, ec.errorFmt("can't copy file to %s: %w", ec.hostAddr, err)
		}
	}
	resp.details = fmt.Sprintf(" {copy: %s}", strings.Join(msgs, ", "))
	return resp, nil
}

// Sync synchronizes files from a source to a destination on a target host.
func (ec *execCmd) Sync(ctx context.Context) (resp execCmdResp, err error) {
	tmpl := ec.templater()
	return ec.syncDirs(ctx, tmpl.apply(ec.cmd.Sync.Source), tmpl.apply(ec.cmd.Sync.Dest))
}

// syncDirs runs the sync command with the variables in src and dst filled in already.
func (ec *execCmd) syncDirs(ctx context.Context, src, dst string) (resp execCmdResp, err error) {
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
	tmpl := ec.templater()
	for _, c := range ec.cmd.MSync {
		src := tmpl.apply(c.Source)
		dst := tmpl.apply(c.Dest)
		msgs = append(msgs, fmt.Sprintf("%s -> %s", src, dst))
		ecSingle := ec
		ecSingle.cmd.Sync = config.SyncInternal{Source: src, Dest: dst, Exclude: c.Exclude, Delete: c.Delete}
		if _, err := ecSingle.syncDirs(ctx, src, dst); err != nil {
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
	tmpl := ec.templater()
	return ec.deleteLocation(ctx, tmpl.apply(ec.cmd.Delete.Location))
}

// deleteLocation runs the delete command with the variables in loc filled in already.
func (ec *execCmd) deleteLocation(ctx context.Context, loc string) (resp execCmdResp, err error) {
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
	tmpl := ec.templater()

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
		if _, err := ecSingle.deleteLocation(ctx, loc); err != nil {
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
	tmpl := ec.templater()
	single, multiRdr := ec.cmd.GetWait(tmpl.exports(), tmpl.applyScript)
	c, script, teardown, err := ec.prepScript(ctx, tmpl, single, multiRdr)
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

	waitCmd := c // both forms prepScript returns already start with "<shell> -c"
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
	tmpl := ec.templater()
	echoCmd := tmpl.apply(ec.cmd.Echo)
	if !strings.HasPrefix(echoCmd, "echo ") {
		echoCmd = fmt.Sprintf("echo %q", echoCmd)
	}
	if ec.cmd.Options.Sudo {
		echoCmd = ec.wrapWithSudo(fmt.Sprintf("%s -c '%s'", ec.shell(), shellquote.Single(echoCmd)))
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
	tmpl := ec.templater()
	file := tmpl.apply(ec.cmd.Line.File)
	match := tmpl.apply(ec.cmd.Line.Match)

	// replace and append are literal text, so a single-quoted value keeps its "$" as is;
	// match and file are regex and path, where "\$" is the right spelling
	replace := tmpl.applyLiteral(ec.cmd.Line.Replace)
	appendLine := tmpl.applyLiteral(ec.cmd.Line.Append)

	// determine the operation and build the command
	var operation string
	var operationCmd string

	switch {
	case ec.cmd.Line.Delete:
		operation = "delete"
		// use sed to delete lines matching the pattern
		operationCmd = fmt.Sprintf("sed -i '\\|%s|d' %s", shellquote.Single(match), file)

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
		operationCmd = fmt.Sprintf("sed -i 's|%s|%s|' %s", shellquote.Single(sedMatch), shellquote.SedReplacement(replace), file)

	case appendLine != "":
		operation = "append"
		// first check if the pattern exists in the file
		checkCmd := fmt.Sprintf("grep -q -e '%s' %s", shellquote.Single(match), file)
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
			operationCmd = fmt.Sprintf("printf '%s%%s\\n' '%s' | sudo tee -a %s > /dev/null", sep, shellquote.Single(appendLine), file)
			if ec.sudoPassword() != "" {
				// stdin of tee is the text, so sudo takes the password in a call of its own and tee uses the cached
				// credentials. ";" keeps tee running where it needs no password and the given one is wrong
				operationCmd = ec.wrapWithSudo("-v") + "; " + operationCmd
			}
		} else {
			operationCmd = fmt.Sprintf("printf '%s%%s\\n' '%s' | tee -a %s > /dev/null", sep, shellquote.Single(appendLine), file)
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

func (ec *execCmd) checkCondition(ctx context.Context) (passed bool, _ error) {
	if ec.cmd.Condition == "" {
		return true, nil // no condition, always allow
	}
	defer func() { ec.passed = &passed }()

	tmpl := ec.templater()
	single, multiRdr, inverted := ec.cmd.GetCondition(tmpl.exports(), tmpl.applyScript)
	c, _, teardown, err := ec.prepScript(ctx, tmpl, single, multiRdr)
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

// textShellRe matches PowerShell, nushell and xonsh. a path in quotes is text for them, they don't run it
var textShellRe = regexp.MustCompile(`(?i)(^|[/\\\s])(pwsh|powershell|nu|xonsh)(-\w+)?(\.exe)?(\s|$)`)

// prepScript passes a single-line command s through, or uploads the script from r to a temporary directory
// and returns the command running it with the function that removes it.
func (ec *execCmd) prepScript(ctx context.Context, tmpl *templater, s string, r io.Reader) (cmd, scr string,
	teardown func() error, err error) {
	if s != "" {
		shell, _, _ := strings.Cut(s, " -c '")
		return s, "", nil, ec.checkFish(tmpl, shell)
	}

	if r == nil {
		return "", "", nil, ec.errorFmt("empty command")
	}

	// multiple commands, create a temporary script
	var buf bytes.Buffer
	if _, err = io.Copy(&buf, r); err != nil {
		return "", "", nil, ec.errorFmt("can't read script: %w", err)
	}
	scr = buf.String()
	shebang, _, _ := strings.Cut(scr, "\n")
	if err := ec.checkFish(tmpl, shebang); err != nil {
		return "", "", nil, err
	}

	// make a temporary file and copy the script to it
	tmp, err := os.CreateTemp("", "spot-script")
	if err != nil {
		return "", "", nil, ec.errorFmt("can't create temporary file: %w", err)
	}
	defer func() {
		// remove local copy of the script after upload or in case of error
		if err := os.Remove(tmp.Name()); err != nil {
			log.Printf("[WARN] can't remove local temp script %s: %v", tmp.Name(), err)
		} else {
			log.Printf("[DEBUG] removed local temp script %s", tmp.Name())
		}
	}()
	if _, err = io.Copy(tmp, &buf); err != nil {
		_ = tmp.Close()
		return "", "", nil, ec.errorFmt("can't copy script to temporary file: %w", err)
	}
	if err = tmp.Close(); err != nil {
		return "", "", nil, ec.errorFmt("can't close temporary file: %w", err)
	}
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
	arg := dst
	// a relative path with plain characters needs no quotes. only a local command gets here with a refused path.
	// some shells, as $SHELL or as the shell of the command, take a quoted path for text and report success
	if config.CheckTempDir("/"+dst) != nil && !textShellRe.MatchString(os.Getenv("SHELL")+" "+ec.shell()) {
		arg = "'" + shellquote.Single("'"+shellquote.Single(dst)+"'") + "'" // for the shell that runs it and for -c
	}
	cmd = fmt.Sprintf("%s -c %s", ec.shell(), arg)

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

// templater fills in the variables of a command: the predefined ones and the ones from its environment
type templater struct {
	hostAddr string
	hostName string
	command  string
	env      map[string]string
	captured map[string]bool // names in env with a value from a command's output, nothing is filled in inside it
	task     *config.Task
	err      error
	fishErr  string // why fish can't read the text, set while the text is filled in
}

// predefinedVars are the variables set by spot, they win over the same names in env
var predefinedVars = []string{"SPOT_REMOTE_HOST", "SPOT_REMOTE_NAME", "SPOT_COMMAND", "SPOT_REMOTE_USER", "SPOT_TASK",
	"SPOT_REMOTE_ADDR", "SPOT_REMOTE_PORT", "SPOT_ERROR"}

// shellNameRe matches a name the shell can read as a variable, such as $NAME, ${NAME:-default} or NAME in $((NAME + 1))
var shellNameRe = regexp.MustCompile(`(\$\{?)?([A-Za-z_][A-Za-z0-9_]*)(\}?)`)

// varNameRe matches a name that is safe in a script. dots and dashes, as in VAR_192.168.1.10, are allowed for the
// names spot fills in by itself
var varNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)

// fillMode defines how variables are filled in
type fillMode struct {
	literal  bool // the text is quoted later, so it needs no shell escapes or braces
	exported bool // the text runs after the exports, so the shell knows the names that refer to themselves
}

// part is a piece of text. name is set for a reference to a variable, with text as it is written, such as ${NAME}.
type part struct{ text, name string }

// apply fills in variables in paths, names and other text that runs without the exports
func (tm *templater) apply(inp string) string {
	return tm.fill(inp, fillMode{})
}

// applyLiteral is apply for text that is quoted later, so the "$" of a value captured in single quotes needs no escape
func (tm *templater) applyLiteral(inp string) string {
	return tm.fill(inp, fillMode{literal: true})
}

// applyScript is apply for a script that runs after the exports. a name with a value that refers to itself, such as
// PATH="$PATH:/opt/bin", is left to the shell.
func (tm *templater) applyScript(inp string) string {
	return tm.fill(inp, fillMode{exported: true})
}

// exports returns the environment as NAME="value", ready for the shell. a name that is not a shell name is left out, as
// no shell exports it, and one with text from a host in it could run there.
func (tm *templater) exports() (res []string) {
	vals := make(map[string]string, len(tm.env))
	for _, name := range slices.Sorted(maps.Keys(tm.env)) {
		if !shellquote.IsName(tm.apply(name)) {
			continue
		}
		if tm.configured(name) {
			parent := name
			if slices.Contains(predefinedVars, name) {
				parent = "" // SPOT_TASK="{SPOT_TASK}" has the built-in in it, not itself
			}
			// inserted text keeps its own quotes, as in a script
			vals[name] = tm.fill(strconv.Quote(tm.env[name]), fillMode{exported: true}, parent)
			continue
		}
		text := strings.TrimPrefix(tm.env[name], sqMarker)
		vals[name] = `"` + shellquote.Double(text) + `"` // the output of a host must not run on another one
		if strings.Contains(text, "${") {
			tm.fishErr = fmt.Sprintf("fish can't read ${ in the value of %s", name)
		}
	}
	for _, name := range tm.exportOrder(vals) {
		res = append(res, tm.apply(name)+"="+vals[name])
	}
	return res
}

// exportOrder returns the names from vals, the values ready for the shell, sorted. only a value with $NAME or ${NAME} of
// a name that refers to itself waits for it, as this one is left to the shell. any other mention of a name, such as
// ${NAME:-default}, keeps the two sorted.
func (tm *templater) exportOrder(vals map[string]string) (res []string) {
	names := slices.Collect(maps.Keys(vals))
	slices.SortFunc(names, func(a, b string) int { return strings.Compare(a+"=", b+"=") }) // DB="${DB1:-x}" goes after DB1

	selfRef := func(name string) bool { return slices.Contains(tm.refs(name), name) }
	uses, mentions := make(map[string][]string), make(map[string][]string)
	for i, name := range names {
		for _, m := range shellNameRe.FindAllStringSubmatch(vals[name], -1) {
			whole := m[1] == "$" || m[1] == "${" && m[3] == "}"
			switch other := m[2]; {
			case other == name:
			case whole && selfRef(other):
				uses[name] = append(uses[name], other)
			case slices.Contains(names[:i], other):
				mentions[name] = append(mentions[name], other)
			case slices.Contains(names[i:], other):
				mentions[other] = append(mentions[other], name)
			}
		}
	}

	for len(names) > 0 {
		left := func(other string) bool { return slices.Contains(names, other) }
		next := slices.IndexFunc(names, func(name string) bool {
			return !slices.ContainsFunc(uses[name], left) && !slices.ContainsFunc(mentions[name], left)
		})
		if next < 0 { // a mention can be just a word, so it gives way to a reference
			next = slices.IndexFunc(names, func(name string) bool {
				used := slices.ContainsFunc(names, func(other string) bool { return slices.Contains(uses[other], name) })
				return used && !slices.ContainsFunc(uses[name], left)
			})
		}
		next = max(0, next)
		res = append(res, names[next])
		names = slices.Delete(names, next, next+1)
	}
	return res
}

// envLoop returns the first chain of different names from env that refer to each other, such as "A -> B -> A"
func (tm *templater) envLoop() (loop string) {
	done := make(map[string]bool)
	var visit func(name string, parents []string)
	visit = func(name string, parents []string) {
		if i := slices.Index(parents, name); i >= 0 {
			if loop == "" && i < len(parents)-1 { // the last one is a value that refers to itself
				loop = strings.Join(parents[i:], " -> ") + " -> " + name
			}
			return
		}
		if done[name] {
			return
		}
		for _, ref := range tm.refs(name) {
			visit(ref, append(parents, name))
		}
		done[name] = true
	}
	for _, name := range slices.Sorted(maps.Keys(tm.env)) {
		visit(name, nil)
	}
	return loop
}

// refs returns the names from env that the value of name refers to, also through the task and command names
func (tm *templater) refs(name string) (res []string) {
	if !tm.configured(name) {
		return nil
	}
	var collect func(text string, parents []string)
	collect = func(text string, parents []string) {
		for _, p := range tm.split(text, parents) {
			switch {
			case p.name == "":
			case tm.scanned(p.name) && !slices.Contains(parents, p.name):
				collect(tm.predefined(p.name), append(parents, p.name))
			case !slices.Contains(predefinedVars, p.name):
				res = append(res, p.name)
			}
		}
	}
	collect(tm.env[name], []string{name})
	return res
}

// scanned reports whether name is set by spot to a text from the playbook, which can have variables in it
func (tm *templater) scanned(name string) bool {
	return name == "SPOT_COMMAND" || name == "SPOT_TASK"
}

// configured reports whether name is a variable from env with a value set by the user, not by a command's output
func (tm *templater) configured(name string) bool {
	val, ok := tm.env[name]
	return ok && !tm.captured[name] && !strings.HasPrefix(val, sqMarker)
}

// fill replaces variables in inp with their values, parents are used as in expand
func (tm *templater) fill(inp string, mode fillMode, parents ...string) string {
	var res strings.Builder
	parts := tm.expand(inp, mode, parents)
	for i, p := range parts {
		if p.name != "" {
			switch { // p.text can have another variable in the name
			case strings.HasPrefix(p.text, "${") || mode.exported && strings.HasPrefix(p.text, "{"):
				p.text = "${" + p.name + "}" // the shell doesn't read {NAME}
			case strings.HasPrefix(p.text, "{"):
				p.text = "{" + p.name + "}"
			default:
				p.text = "$" + p.name
			}
			if !mode.literal && p.text == "$"+p.name && i+1 < len(parts) && tm.startsWithNameChar(parts[i+1].text) {
				p.text = "${" + p.name + "}" // or the next value becomes a part of the name
			}
			if strings.HasPrefix(p.text, "${") {
				tm.fishErr = fmt.Sprintf("fish can't read ${%s}, use $%s with no letter, digit or _ right after it", p.name, p.name)
			}
		}
		res.WriteString(p.text)
	}
	return res.String()
}

// expand splits inp with its variables replaced, through any number of references. the values go in as they are, and
// only the ones written in the playbook are looked at for more variables.
// parents are the names being replaced already, a reference to one of them stays in the result.
func (tm *templater) expand(inp string, mode fillMode, parents []string) (res []part) {
	for _, p := range tm.split(inp, parents) {
		val, singleQuoted := strings.CutPrefix(tm.env[p.name], sqMarker)
		switch {
		case p.name == "":
			res = append(res, p)
		case p.name == "SPOT_ERROR" && len(parents) > 0:
			// the error goes only to the text of on_error, not to the values from env
		case slices.Contains(parents, p.name):
			res = append(res, p)
		case tm.scanned(p.name):
			res = append(res, tm.expand(tm.predefined(p.name), mode, append(parents, p.name))...)
		case slices.Contains(predefinedVars, p.name):
			res = append(res, part{text: tm.predefined(p.name)})
		case singleQuoted && !mode.literal:
			res = append(res, part{text: strings.ReplaceAll(val, "$", `\$`)})
		case singleQuoted || tm.captured[p.name]:
			res = append(res, part{text: val})
		case mode.exported && slices.Contains(tm.refs(p.name), p.name):
			res = append(res, p)
		default:
			res = append(res, tm.expand(val, mode, append(parents, p.name))...)
		}
	}
	return slices.DeleteFunc(res, func(p part) bool { return p.text == "" })
}

// split cuts inp into references to known names, written as $NAME, ${NAME} or {NAME}, and the text between them.
// parents are used as in expand.
func (tm *templater) split(inp string, parents []string) (res []part) {
	names := slices.Concat(predefinedVars, slices.Sorted(maps.Keys(tm.env)))
	plain := func(s string) (res part) {
		for _, name := range names {
			for _, ref := range []string{"${" + name + "}", "{" + name + "}", "$" + name} {
				if !strings.HasPrefix(s, ref) || ref == "$"+name && tm.startsWithNameChar(s[len(ref):]) {
					continue
				}
				if len(ref) > len(res.text) { // a registered name can have dots, and $VER.1 has to win over $VER
					res = part{text: ref, name: name}
				}
			}
		}
		return res
	}

	refs := make([]part, len(inp))       // by position in inp
	for i := len(inp) - 1; i >= 0; i-- { // from the end, as a composed name needs the references inside it
		if inp[i] != '$' && inp[i] != '{' {
			continue
		}
		if refs[i] = plain(inp[i:]); refs[i].name == "" {
			refs[i] = tm.composed(inp[i:], refs[i:], names, parents)
		}
	}

	start := 0
	for i := 0; i < len(inp); i++ {
		if ref := refs[i]; ref.name != "" {
			res = append(res, part{text: inp[start:i]}, ref)
			start = i + len(ref.text)
			i = start - 1
		}
	}
	return append(res, part{text: inp[start:]})
}

// composed returns the reference at the start of inp if its name has other variables in it, such as
// {DIR_{SPOT_REMOTE_NAME}}, and is one of names. refs are the references inside inp by position.
func (tm *templater) composed(inp string, refs []part, names, parents []string) (res part) {
	braces, end := strings.HasPrefix(strings.TrimPrefix(inp, "$"), "{"), 1
	if strings.HasPrefix(inp, "${") {
		end = 2
	}
	var name strings.Builder
	found := false
	for ; ; end++ {
		rest := inp[end:]
		if found && (braces && strings.HasPrefix(rest, "}") || !braces && !tm.startsWithNameChar(rest)) &&
			slices.Contains(names, name.String()) {
			res = part{text: inp[:end], name: name.String()} // a longer one can follow, as a name can have dots
			if braces {
				res.text += "}"
			}
		}
		if rest == "" {
			return res
		}
		ref := refs[end]
		switch {
		case ref.name != "" && res.text == inp[:end]:
			return res // $DIR_{A}{B} is DIR_{A} followed by B
		case ref.name != "":
			for _, p := range tm.expand(ref.text, fillMode{}, parents) {
				name.WriteString(p.text)
			}
			found = true
			end += len(ref.text) - 1
		case tm.startsWithNameChar(rest) || rest[0] == '.' || rest[0] == '-':
			name.WriteByte(rest[0])
		default:
			return res
		}
	}
}

func (tm *templater) startsWithNameChar(s string) bool {
	return s != "" && (s[0] == '_' || (s[0] >= '0' && s[0] <= '9') || (s[0] >= 'a' && s[0] <= 'z') || (s[0] >= 'A' && s[0] <= 'Z'))
}

// predefined returns the value of a variable set by spot
func (tm *templater) predefined(name string) string {
	addr, port, err := net.SplitHostPort(tm.hostAddr)
	if err != nil {
		addr, port = tm.hostAddr, "22" // default ssh port
	}
	switch name {
	case "SPOT_REMOTE_HOST":
		return tm.hostAddr
	case "SPOT_REMOTE_NAME":
		return tm.hostName
	case "SPOT_COMMAND":
		return tm.command
	case "SPOT_REMOTE_USER":
		return tm.task.User
	case "SPOT_TASK":
		return tm.task.Name
	case "SPOT_REMOTE_ADDR":
		return addr
	case "SPOT_REMOTE_PORT":
		return port
	case "SPOT_ERROR":
		if tm.err != nil {
			return tm.err.Error()
		}
	}
	return ""
}

func (ec *execCmd) templater() *templater {
	if ec.filledBy != nil {
		return ec.filledBy
	}
	return &templater{hostAddr: ec.hostAddr, hostName: ec.hostName, task: ec.tsk, command: ec.cmd.Name,
		env: ec.cmd.Environment, captured: ec.cmd.Captured}
}

var fishRe = regexp.MustCompile(`(^|[/!\s])fish(\s|$)`)

// checkFish fails a command that runs in fish, by its shell or shebang, with a name in braces in the text.
// fish doesn't read ${NAME}, and fish 3 reports success for a single-line command it refused to run.
func (ec *execCmd) checkFish(tmpl *templater, shell string) error {
	if tmpl.fishErr == "" || !fishRe.MatchString(shell) {
		return nil
	}
	return ec.errorFmt("%s", tmpl.fishErr)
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
	if password := ec.sudoPassword(); password != "" {
		// note: password will be briefly visible in process list on remote host
		return fmt.Sprintf("printf '%%s\\n' '%s' | sudo -S %s", shellquote.Single(password), cmd)
	}
	// fallback to passwordless sudo
	return fmt.Sprintf("sudo %s", cmd)
}

func (ec *execCmd) sudoPassword() string {
	if ec.cmd.Options.SudoPassword == "" || ec.cmd.Secrets == nil {
		return ""
	}
	password, ok := ec.cmd.Secrets[ec.cmd.Options.SudoPassword]
	if !ok {
		log.Printf("[WARN] sudo_password refers to missing secret key: %s", ec.cmd.Options.SudoPassword)
	}
	return password
}
