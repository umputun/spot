package executor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/go-pkgz/fileutils"

	"github.com/umputun/spot/internal/shellquote"
)

// Local is a runner for local execution. Similar to remote, but without ssh, just exec on localhost and local copy/delete/sync
type Local struct {
	logs Logs
}

// NewLocal creates new executor for local run
func NewLocal(logs Logs) *Local {
	return &Local{logs: logs}
}

// Run executes command on local hostAddr, inside the shell
func (l *Local) Run(ctx context.Context, cmd string, opts *RunOpts) (out []string, err error) {
	shell := func() string {
		if strings.HasPrefix(cmd, "sh -c") {
			return "sh" // command has sh -c prefix, so use sh
		}
		envShell := os.Getenv("SHELL")
		if envShell == "" {
			return "/bin/sh" // default to /bin/sh
		}
		return envShell // use SHELL env var
	}

	if rest, found := strings.CutPrefix(cmd, shell()+" -c "); found {
		// strip sh -c 'command' to just command to avoid double shell
		body, quoted := shellquote.Unquote(rest)
		if !quoted {
			body = strings.TrimSuffix(strings.TrimPrefix(rest, "'"), "'")
		}
		cmd = body
	}
	command := exec.CommandContext(ctx, shell(), "-c", cmd) // nolint

	outLog := l.logs.Out.WithHost("localhost", "")
	errLog := l.logs.Err.WithHost("localhost", "")
	outLog.Write([]byte(cmd)) // nolint

	capture := newLineCapture(opts)
	mwr := io.MultiWriter(outLog, capture)
	command.Stdout, command.Stderr = mwr, errLog
	err = command.Run()
	if err != nil {
		return nil, err
	}

	return capture.result(), nil
}

// Upload just copy file from one place to another
func (l *Local) Upload(ctx context.Context, src, dst string, opts *UpDownOpts) (err error) {
	// an empty dst would put several matches at the filesystem root, since they are joined as dst + "/" + name
	if dst == "" {
		return fmt.Errorf("can't copy %s: empty destination", src)
	}

	// check if the local parameter contains a glob pattern
	matches, err := filepath.Glob(src)
	if err != nil {
		return fmt.Errorf("failed to expand glob pattern %s: %w", src, err)
	}

	if len(matches) == 0 { // no match
		return fmt.Errorf("source file %q not found", src)
	}

	var mkdir, chmodX bool
	var exclude []string

	if opts != nil {
		mkdir = opts.Mkdir
		exclude = opts.Exclude
		chmodX = opts.ChmodX
	}

	// with multiple matches or a trailing slash dst is a directory; a single match goes into dst when it is an
	// existing directory and the caller asked for it
	dstIsDir := len(matches) > 1 || strings.HasSuffix(dst, "/")
	if !dstIsDir && opts != nil && opts.IntoDir {
		if fi, e := os.Stat(dst); e == nil && fi.IsDir() {
			dstIsDir = true
		}
	}

	mkdirTarget := ""
	// cut by string: filepath.Dir resolves ".." lexically, the filesystem after following symlinks
	if i := strings.LastIndexAny(dst, "/"+string(filepath.Separator)); i > 0 {
		mkdirTarget = dst[:i]
	}
	if dstIsDir {
		mkdirTarget = dst
	}
	if mkdir && mkdirTarget != "" {
		if err = os.MkdirAll(mkdirTarget, 0o750); err != nil {
			return fmt.Errorf("can't create local dir %s: %w", mkdirTarget, err)
		}
	}

	for _, match := range matches {
		if err := ctx.Err(); err != nil { // honor cancellation between files
			return err
		}
		relPath, e := filepath.Rel(filepath.Dir(src), match)
		if e != nil {
			return fmt.Errorf("failed to build relative path for %s: %w", match, e)
		}
		// check source file info; check exclusion before the stat error so an excluded broken symlink
		// is skipped instead of failing the whole upload
		srcInfo, statErr := os.Stat(match)
		isDir := statErr == nil && srcInfo.IsDir()
		if isExcluded(relPath, isDir, exclude) {
			continue
		}
		if statErr != nil {
			return fmt.Errorf("failed to stat source file %s: %w", match, statErr)
		}

		destination := dst
		if dstIsDir {
			destination = strings.TrimRight(dst, "/") + "/" + filepath.Base(match)
		}
		mode := srcInfo.Mode()
		if chmodX {
			mode |= 0o111
		}

		// check destination file info
		dstInfo, err := os.Stat(destination)
		if err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("failed to stat destination file %s: %w", destination, err)
		}

		// if destination file exists, and source and destination have the same size and modification time, skip copying
		forced := opts != nil && opts.Force
		isSame := func() bool {
			return srcInfo.Size() == dstInfo.Size() && srcInfo.ModTime().Equal(dstInfo.ModTime()) &&
				mode == dstInfo.Mode()
		}
		if err == nil && !forced && isSame() {
			log.Printf("[DEBUG] skip copying %s to %s, same size and modification time", match, destination)
			continue
		}
		// copying a file onto itself truncates it before anything is read
		if err == nil && srcInfo.Mode().IsRegular() && os.SameFile(srcInfo, dstInfo) {
			log.Printf("[DEBUG] skip copying %s to %s, same file", match, destination)
			if mode == dstInfo.Mode() { // chmod needs ownership even when nothing changes
				continue
			}
			if err = os.Chmod(destination, mode); err != nil {
				return fmt.Errorf("can't set mode of %s: %w", destination, err)
			}
			continue
		}
		// copyFile would truncate the destination before reading the directory fails
		if srcInfo.IsDir() {
			return fmt.Errorf("can't copy local file from %s to %s: source is a directory", match, destination)
		}

		if err = l.copyFile(match, destination, mode); err != nil {
			return fmt.Errorf("can't copy local file from %s to %s: %w", match, dst, err)
		}
	}
	return nil
}

// Download just copy file from one place to another
func (l *Local) Download(ctx context.Context, src, dst string, opts *UpDownOpts) (err error) {
	return l.Upload(ctx, src, dst, opts) // same as upload for local
}

// Sync directories from src to dst
func (l *Local) Sync(ctx context.Context, src, dst string, opts *SyncOpts) ([]string, error) {
	excl := []string{}
	if opts != nil {
		excl = opts.Exclude
	}
	copiedFiles, err := l.syncSrcToDst(ctx, src, dst, excl)
	if err != nil {
		return nil, err
	}

	if opts != nil && opts.Delete {
		if err := l.removeExtraDstFiles(ctx, src, dst, excl); err != nil {
			return nil, err
		}
	}

	return copiedFiles, nil
}

// Delete file or directory
func (l *Local) Delete(ctx context.Context, remoteFile string, opts *DeleteOpts) (err error) {
	recursive := opts != nil && opts.Recursive
	if !recursive {
		return os.Remove(remoteFile)
	}

	var exclude []string
	if opts != nil {
		exclude = opts.Exclude
	}

	return l.deletePath(ctx, remoteFile, exclude)
}

// Close does nothing for local
func (l *Local) Close() error { return nil }

func (l *Local) syncSrcToDst(ctx context.Context, src, dst string, excl []string) ([]string, error) {
	var copiedFiles []string

	// unlike Walk, WalkDir skips an excluded directory before trying to read it
	err := filepath.WalkDir(src, func(srcPath string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if ctx.Err() != nil {
			return ctx.Err()
		}

		relPath, err := filepath.Rel(src, srcPath)
		if err != nil {
			return err
		}
		if isExcluded(relPath, entry.IsDir(), excl) {
			if entry.IsDir() && relPath != "." { // a pattern like ".*" matches the root too
				return filepath.SkipDir
			}
			return nil
		}

		info, err := entry.Info()
		if err != nil {
			return err
		}
		dstPath := filepath.Join(dst, relPath)
		if info.IsDir() {
			if _, err := os.Stat(dstPath); errors.Is(err, os.ErrNotExist) {
				err := os.Mkdir(dstPath, info.Mode())
				if err != nil {
					return err
				}
			}
			return nil
		}

		if err := fileutils.CopyFile(srcPath, dstPath); err != nil {
			return err
		}
		if err := os.Chmod(dstPath, info.Mode()); err != nil {
			return err
		}
		copiedFiles = append(copiedFiles, relPath)
		return nil
	})

	if err != nil {
		return nil, err
	}

	return copiedFiles, nil
}

func (l *Local) removeExtraDstFiles(ctx context.Context, src, dst string, excl []string) error {
	var pathsToDelete []string

	// unlike Walk, WalkDir skips an excluded directory before trying to read it
	err := filepath.WalkDir(dst, func(dstPath string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if ctx.Err() != nil {
			return ctx.Err()
		}

		relPath, err := filepath.Rel(dst, dstPath)
		if err != nil {
			return err
		}
		if relPath == "." {
			return nil
		}

		// excluded paths are not synced, so they are kept on the destination like the remote sync does
		if isExcluded(relPath, entry.IsDir(), excl) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		// a directory holding an excluded path is kept; its other content is still checked
		if entry.IsDir() && isExcludedSubPath(relPath, excl) {
			return nil
		}

		srcPath := filepath.Join(src, relPath)
		if _, err := os.Stat(srcPath); errors.Is(err, os.ErrNotExist) {
			pathsToDelete = append(pathsToDelete, dstPath)
		}

		return nil
	})

	if err != nil {
		return err
	}

	// remove files and directories in reverse order
	for _, dstPath := range slices.Backward(pathsToDelete) {
		if e := os.RemoveAll(dstPath); e != nil {
			return e
		}
	}

	return nil
}

// nolint
func (l *Local) copyFile(src, dst string, mode os.FileMode) error {
	srcFile, err := os.Open(src)
	if err != nil {
		return err
	}
	defer srcFile.Close()

	dstFile, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer dstFile.Close()

	if _, err := io.Copy(dstFile, srcFile); err != nil {
		return err
	}

	if err := dstFile.Sync(); err != nil {
		return err
	}

	if err := os.Chmod(dst, mode); err != nil {
		return err
	}

	return nil
}

func (l *Local) deletePath(ctx context.Context, src string, excl []string) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}

	if !info.IsDir() || len(excl) == 0 {
		return os.RemoveAll(src)
	}

	hasExclusion := false
	err = filepath.WalkDir(src, func(filePath string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if ctx.Err() != nil {
			return ctx.Err()
		}

		relPath, err := filepath.Rel(src, filePath)
		if err != nil {
			return err
		}

		if relPath == "." {
			return nil
		}

		if isExcluded(relPath, entry.IsDir(), excl) {
			hasExclusion = true
			if entry.IsDir() {
				return filepath.SkipDir
			}

			return nil
		}

		if entry.IsDir() && isExcludedSubPath(relPath, excl) {
			return nil
		}

		if !entry.IsDir() {
			return os.Remove(filePath)
		}

		err = os.RemoveAll(filePath)
		if err != nil {
			return err
		}

		return filepath.SkipDir
	})

	if err != nil {
		return err
	}

	// remove the whole directory if there are no actual exclusions. warn first, a mistyped
	// exclude pattern that matches nothing would otherwise delete the whole tree silently.
	if !hasExclusion {
		log.Printf("[WARN] no exclude pattern matched anything under %s, removing it entirely", src)
		return os.RemoveAll(src)
	}

	return nil
}
