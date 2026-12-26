package executor

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRun(t *testing.T) {
	ctx := context.Background()
	l := NewLocal(MakeLogs(true, false, nil))

	t.Run("single line out, success", func(t *testing.T) {
		out, e := l.Run(ctx, "echo 'hello world'", nil)
		require.NoError(t, e)
		assert.Equal(t, []string{"hello world"}, out)
	})

	t.Run("single line with sh -c, success", func(t *testing.T) {
		out, e := l.Run(ctx, "sh -c echo hello world", nil)
		require.NoError(t, e)
		assert.Equal(t, []string{"hello world"}, out)
	})

	t.Run("single line with sh -c with single quotes, success", func(t *testing.T) {
		out, e := l.Run(ctx, "sh -c 'echo hello world'", nil)
		require.NoError(t, e)
		assert.Equal(t, []string{"hello world"}, out)
	})

	t.Run("quoted command with sh -c, success", func(t *testing.T) {
		out, e := l.Run(ctx, `sh -c 'echo '\''a  b'\''; echo "it'\''s"; printf %s '\''c'\\'.d'\'''`, nil)
		require.NoError(t, e)
		assert.Equal(t, []string{"a  b", "it's", `c\.d`}, out)
	})

	t.Run("sh -c with quotes that are not escaped, success", func(t *testing.T) {
		out, e := l.Run(ctx, "sh -c 'echo 'hello  world''", nil)
		require.NoError(t, e)
		assert.Equal(t, []string{"hello  world"}, out)
	})

	t.Run("shell of the command", func(t *testing.T) {
		tbl := []struct{ name, env, cmd, want string }{
			{name: "sh with another SHELL", env: "/bin/bash", cmd: `sh -c 'echo $0'`, want: "sh"},
			{name: "sh with no SHELL", env: "", cmd: `sh -c 'echo $0'`, want: "sh"},
			{name: "same as SHELL", env: "/bin/bash", cmd: `/bin/bash -c 'echo $0'`, want: "/bin/bash"},
			{name: "body starts with sh -c", env: "/bin/bash", cmd: `/bin/bash -c 'sh -c true; echo $0'`, want: "/bin/bash"},
			{name: "full path, not SHELL", env: "/bin/bash", cmd: `/bin/sh -c 'echo $0'`, want: "/bin/sh"},
			{name: "no shell in the command", env: "/bin/bash", cmd: `echo $0`, want: "/bin/bash"},
			{name: "no shell in the command, no SHELL", env: "", cmd: `echo $0`, want: "/bin/sh"},
		}
		for _, tt := range tbl {
			t.Run(tt.name, func(t *testing.T) {
				t.Setenv("SHELL", tt.env)
				out, e := l.Run(ctx, tt.cmd, nil)
				require.NoError(t, e)
				assert.Equal(t, []string{tt.want}, out)
			})
		}
	})

	t.Run("single line out fail", func(t *testing.T) {
		_, e := l.Run(ctx, "nonexistent-command", nil)
		require.Error(t, e)
	})

	t.Run("multi line out success", func(t *testing.T) {
		// prepare the test environment
		_, err := l.Run(ctx, "mkdir -p /tmp/st", nil)
		require.NoError(t, err)
		_, err = l.Run(ctx, "cp testdata/data1.txt /tmp/st/data1.txt", nil)
		require.NoError(t, err)
		_, err = l.Run(ctx, "cp testdata/data2.txt /tmp/st/data2.txt", nil)
		require.NoError(t, err)

		out, err := l.Run(ctx, "ls -1 /tmp/st", nil)
		require.NoError(t, err)
		assert.Len(t, out, 2)
		assert.Equal(t, "data1.txt", out[0])
		assert.Equal(t, "data2.txt", out[1])
	})

	t.Run("multi line out fail", func(t *testing.T) {
		_, err := l.Run(ctx, "nonexistent-command", nil)
		require.Error(t, err)
	})

	t.Run("find out", func(t *testing.T) {
		out, e := l.Run(ctx, "find /tmp/st -type f", nil)
		require.NoError(t, e)
		slices.Sort(out)
		assert.Contains(t, out, "/tmp/st/data1.txt")
		assert.Contains(t, out, "/tmp/st/data2.txt")
	})

	t.Run("line over the scanner buffer limit", func(t *testing.T) {
		quiet := NewLocal(MakeLogs(false, false, nil)) // non-verbose logs go to the std logger, muted below
		defer log.SetOutput(os.Stderr)
		log.SetOutput(io.Discard)

		out, e := quiet.Run(ctx, "head -c 100000 /dev/zero | tr '\\0' 'x'", nil)
		require.NoError(t, e)
		require.Len(t, out, 1)
		assert.Len(t, out[0], 100000)
	})

	t.Run("with secrets", func(t *testing.T) {
		stdout := captureStdOut(t, func() {
			l := NewLocal(MakeLogs(true, false, []string{"data2"}))
			out, e := l.Run(ctx, "find /tmp/st -type f", nil)
			require.NoError(t, e)
			slices.Sort(out)
			assert.Equal(t, []string{"/tmp/st/data1.txt", "/tmp/st/data2.txt"}, out)
		})

		t.Logf("capturedStdout:\n%s", stdout)
		assert.NotContains(t, stdout, "data2", "captured stdout should not contain secrets")
		assert.Contains(t, stdout, "****", "captured stdout should contain masked secrets")
	})
}

func TestUploadAndDownload(t *testing.T) {
	testCases := []struct {
		name        string
		srcContent  string
		dstDir      string
		mkdir       bool
		force       bool
		expectError bool
		expectLog   string
		setupDst    bool // new flag to indicate whether to setup destination file before upload
	}{
		{
			name:        "successful upload with mkdir=true",
			srcContent:  "test content",
			dstDir:      "dst",
			mkdir:       true,
			force:       false,
			expectError: false,
			expectLog:   "",
		},
		{
			name:        "successful upload with mkdir=false",
			srcContent:  "test content",
			dstDir:      "",
			mkdir:       false,
			force:       false,
			expectError: false,
			expectLog:   "",
		},
		{
			name:        "failed upload with non-existent directory and mkdir=false",
			srcContent:  "test content",
			dstDir:      "nonexistent",
			mkdir:       false,
			force:       false,
			expectError: true,
			expectLog:   "",
		},
		{
			name:        "successful force upload with same content",
			srcContent:  "test content",
			dstDir:      "dst",
			mkdir:       true,
			force:       true,
			expectError: false,
			expectLog:   "",
			setupDst:    true, // set up destination file before upload
		},
		{
			name:        "skip non-force upload with same content",
			srcContent:  "test content",
			dstDir:      "dst",
			mkdir:       true,
			force:       false,
			expectError: false,
			expectLog:   "[DEBUG] skip copying",
			setupDst:    true, // set up destination file before upload
		},
	}

	type fn func(ctx context.Context, src, dst string, opts *UpDownOpts) (err error)
	l := &Local{}
	fns := []struct {
		name string
		fn   fn
	}{
		{"upload", l.Upload},
		{"download", l.Download},
	}

	for _, tc := range testCases {
		for _, fn := range fns {
			t.Run(tc.name+"#"+fn.name, func(t *testing.T) {
				var logBuf bytes.Buffer
				log.SetOutput(&logBuf)
				defer func() {
					log.SetOutput(os.Stderr)
				}()

				srcFile, err := os.CreateTemp("", "src")
				require.NoError(t, err)
				defer os.Remove(srcFile.Name())

				_, err = srcFile.WriteString(tc.srcContent)
				require.NoError(t, err)
				srcFile.Close()

				baseDstDir := t.TempDir()

				dstDir := baseDstDir
				if tc.dstDir != "" {
					dstDir = filepath.Join(baseDstDir, tc.dstDir)
				}

				dstFile := filepath.Join(dstDir, filepath.Base(srcFile.Name()))

				if tc.setupDst {
					srcInfo, serr := os.Stat(srcFile.Name())
					require.NoError(t, serr)

					// ensure the destination directory is created
					err = os.MkdirAll(filepath.Dir(dstFile), 0o750)
					require.NoError(t, err)

					// set up destination file with the same content as source
					err = os.WriteFile(dstFile, []byte(tc.srcContent), 0o644)
					require.NoError(t, err)

					// set the modification time to be the same as the source file
					err = os.Chtimes(dstFile, srcInfo.ModTime(), srcInfo.ModTime())
					require.NoError(t, err)

					// set the chmod
					err = os.Chmod(dstFile, srcInfo.Mode())
					require.NoError(t, err)
				}

				err = fn.fn(context.Background(), srcFile.Name(), dstFile, &UpDownOpts{Mkdir: tc.mkdir, Force: tc.force})

				if tc.expectError {
					assert.Error(t, err, "expected an error")
					return
				}

				require.NoError(t, err, "unexpected error")

				dstContent, err := os.ReadFile(dstFile)
				require.NoError(t, err)
				assert.Equal(t, tc.srcContent, string(dstContent), "uploaded content should match source content")

				// check if expected log is in the log output
				if tc.expectLog != "" {
					assert.Contains(t, logBuf.String(), tc.expectLog, "expected log message not found")
				}
			})
		}
	}
}

func TestUploadDownloadWithGlob(t *testing.T) {
	tmpDir := t.TempDir()

	data1File := filepath.Join(tmpDir, "data1.txt")
	err := os.WriteFile(data1File, []byte("data1 content"), 0o644)
	require.NoError(t, err)

	data2File := filepath.Join(tmpDir, "data2.txt")
	err = os.WriteFile(data2File, []byte("data2 content"), 0o644)
	require.NoError(t, err)

	// create a temporary destination directory
	dstDir := t.TempDir()

	type fn func(ctx context.Context, src, dst string, opts *UpDownOpts) (err error)

	l := &Local{}
	fns := []struct {
		name string
		fn   fn
	}{{"upload", l.Upload}}

	for _, tc := range []struct {
		name        string
		src         string
		dst         string
		mkdir       bool
		expectError bool
	}{
		{
			name:  "successful upload with mkdir=true",
			src:   filepath.Join(tmpDir, "*.txt"),
			dst:   dstDir,
			mkdir: true,
		},
		{
			name: "successful upload with mkdir=false",
			src:  filepath.Join(tmpDir, "*.txt"),
			dst:  dstDir,
		},
		{
			name:        "failed upload with non-existent source file",
			src:         filepath.Join(tmpDir, "nonexistent.txt"),
			dst:         dstDir,
			mkdir:       false,
			expectError: true,
		},
		{
			name:        "failed upload with non-existent directory and mkdir=false",
			src:         filepath.Join(tmpDir, "*.txt"),
			dst:         filepath.Join(tmpDir, "nonexistent", "dst"),
			mkdir:       false,
			expectError: true,
		},
		{
			name:        "failed upload with invalid glob pattern",
			src:         filepath.Join(tmpDir, "*.txt["),
			dst:         dstDir,
			mkdir:       false,
			expectError: true,
		},
	} {
		for _, fn := range fns {
			t.Run(fmt.Sprintf("%s#%s", tc.name, fn.name), func(t *testing.T) {
				err := fn.fn(context.Background(), tc.src, tc.dst, &UpDownOpts{Mkdir: tc.mkdir})
				if tc.expectError {
					assert.Error(t, err, "expected an error")
					return
				}

				require.NoError(t, err, "unexpected error")

				// assert that all files were uploaded
				files, err := os.ReadDir(dstDir)
				require.NoError(t, err)
				assert.Len(t, files, 2, "unexpected number of uploaded files")

				// assert that the contents of the uploaded files match the contents of the source files
				for _, f := range files {
					dstContent, err := os.ReadFile(filepath.Join(dstDir, f.Name()))
					require.NoError(t, err)
					assert.Equal(t, fmt.Sprintf("data%d content", f.Name()[4]-'0'), string(dstContent),
						"uploaded content should match source content")
				}
			})
		}
	}
}

func TestUploadDownloadWithExclude(t *testing.T) {
	l := &Local{}

	for _, tc := range []struct {
		name         string
		src          string
		dst          string
		mkdir        bool
		excl         []string
		dstStructure map[string]string
		expectError  bool
	}{
		{
			name: "successful upload with mkdir=true and excluded file",
			src:  "*.txt",
			dstStructure: map[string]string{
				"data1.txt": "data1 content",
			},
			mkdir: true,
			excl:  []string{"data2.txt"},
		},
		{
			name: "successful upload with mkdir=true and excluded glob",
			src:  "*.txt",
			dstStructure: map[string]string{
				"data2.txt": "data2 content",
			},
			mkdir: true,
			excl:  []string{"data1.*"},
		},
	} {

		t.Run(fmt.Sprintf("%s#%s", tc.name, tc.name), func(t *testing.T) {
			tmpDir := t.TempDir()

			data1File := filepath.Join(tmpDir, "data1.txt")
			err := os.WriteFile(data1File, []byte("data1 content"), 0o644)
			require.NoError(t, err)

			data2File := filepath.Join(tmpDir, "data2.txt")
			err = os.WriteFile(data2File, []byte("data2 content"), 0o644)
			require.NoError(t, err)

			// create a temporary destination directory
			dstDir := t.TempDir()

			if tc.src != "" {
				dstDir = filepath.Join(dstDir, tc.dst)
			}

			err = l.Upload(context.Background(), filepath.Join(tmpDir, tc.src), dstDir, &UpDownOpts{Mkdir: tc.mkdir, Exclude: tc.excl})

			if tc.expectError {
				assert.Error(t, err, "expected an error")
				return
			}

			require.NoError(t, err, "unexpected error")

			// assert that all files were uploaded
			files, err := os.ReadDir(dstDir)
			require.NoError(t, err)
			assert.Len(t, files, len(tc.dstStructure), "unexpected number of uploaded files")

			// assert that the contents of the uploaded files match the contents of the source files
			for name, content := range tc.dstStructure {
				dstContent, err := os.ReadFile(filepath.Join(dstDir, name))
				require.NoError(t, err)
				assert.Equal(t, content, string(dstContent), "uploaded content should match source content")
			}
		})

	}
}

func TestLocal_Sync(t *testing.T) {

	testCases := []struct {
		name         string
		srcStructure map[string]string
		dstStructure map[string]string
		del          bool
		exclude      []string
		expected     []string
	}{
		{
			name: "sync non-empty src to empty dst",
			srcStructure: map[string]string{
				"file1.txt": "content1",
				"file2.txt": "content2",
			},
			dstStructure: nil,
			del:          false,
			expected: []string{
				"file1.txt",
				"file2.txt",
			},
		},
		{
			name: "sync non-empty src to empty dst with exclude",
			srcStructure: map[string]string{
				"file1.txt": "content1",
				"file2.txt": "content2",
			},
			dstStructure: nil,
			del:          false,
			exclude:      []string{"file1.txt"},
			expected: []string{
				"file2.txt",
			},
		},
		{
			name: "sync with path and with exclude",
			srcStructure: map[string]string{
				"d1/file1.txt": "content1",
				"d1/file2.txt": "content2",
				"d2/file3.txt": "content2",
			},
			dstStructure: nil,
			del:          false,
			exclude:      []string{"d1/*"},
			expected: []string{
				"d2/file3.txt",
			},
		},
		{
			name: "sync non-empty src to non-empty dst with no extra files",
			srcStructure: map[string]string{
				"file1.txt": "content1",
				"file2.txt": "content2",
			},
			dstStructure: map[string]string{
				"file1.txt": "old content",
				"file2.txt": "old content",
			},
			del: false,
			expected: []string{
				"file1.txt",
				"file2.txt",
			},
		},
		{
			name: "sync non-empty src to non-empty dst with extra files and del=false",
			srcStructure: map[string]string{
				"file1.txt": "content1",
			},
			dstStructure: map[string]string{
				"file1.txt": "old content",
				"file2.txt": "old content",
			},
			del: false,
			expected: []string{
				"file1.txt",
			},
		},
		{
			name: "sync non-empty src to non-empty dst with extra files and del=true",
			srcStructure: map[string]string{
				"file1.txt": "content1",
			},
			dstStructure: map[string]string{
				"file1.txt": "old content",
				"file2.txt": "old content",
			},
			del: true,
			expected: []string{
				"file1.txt",
			},
		},
		{
			name: "sync non-empty src to non-empty dst with extra files, empty dirs and del=true",
			srcStructure: map[string]string{
				"file1.txt": "content1",
			},
			dstStructure: map[string]string{
				"file1.txt":      "old content",
				"file2.txt":      "old content",
				"dir1/file3.txt": "content3",
			},
			del: true,
			expected: []string{
				"file1.txt",
			},
		},
		{
			name: "sync non-empty src to non-empty dst with extra nested files and del=true",
			srcStructure: map[string]string{
				"file1.txt":      "content1",
				"dir1/file2.txt": "content2",
			},
			dstStructure: map[string]string{
				"file1.txt":      "old content",
				"dir1/file2.txt": "old content",
				"dir1/file3.txt": "content3",
			},
			del: true,
			expected: []string{
				"file1.txt",
				"dir1/file2.txt",
			},
		},
		{
			name: "sync non-empty src to non-empty dst with extra nested files and empty dirs and del=true",
			srcStructure: map[string]string{
				"file1.txt":      "content1",
				"dir1/file2.txt": "content2",
			},
			dstStructure: map[string]string{
				"file1.txt":      "old content",
				"dir1/file2.txt": "old content",
				"dir1/file3.txt": "content3",
				"dir2/dir3/":     "",
			},
			del: true,
			expected: []string{
				"file1.txt",
				"dir1/file2.txt",
			},
		},
		{
			name: "sync non-empty src to non-empty dst with extra nested files, empty dirs, and del=false",
			srcStructure: map[string]string{
				"file1.txt":      "content1",
				"dir1/file2.txt": "content2",
			},
			dstStructure: map[string]string{
				"file1.txt":      "old content",
				"dir1/file2.txt": "old content",
				"dir1/file3.txt": "content3",
				"dir2/dir3/":     "",
			},
			del: false,
			expected: []string{
				"file1.txt",
				"dir1/file2.txt",
			},
		},
	}

	svc := Local{}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			srcDir := t.TempDir()
			dstDir := t.TempDir()

			var err error
			for name, content := range tc.srcStructure {
				os.MkdirAll(filepath.Join(srcDir, filepath.Dir(name)), 0o700)
				err = os.WriteFile(filepath.Join(srcDir, name), []byte(content), 0o644)
				require.NoError(t, err)
			}

			for name, content := range tc.dstStructure {
				if content == "" {
					// create a directory if the content is an empty string
					err = os.MkdirAll(filepath.Join(dstDir, name), 0o700)
					require.NoError(t, err)
				} else {
					// create a file with the specified content
					os.MkdirAll(filepath.Join(dstDir, filepath.Dir(name)), 0o700)
					err = os.WriteFile(filepath.Join(dstDir, name), []byte(content), 0o644)
					require.NoError(t, err)
				}
			}

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			copiedFiles, err := svc.Sync(ctx, srcDir, dstDir, &SyncOpts{Delete: tc.del, Exclude: tc.exclude})
			require.NoError(t, err)
			assert.ElementsMatch(t, tc.expected, copiedFiles)

			for _, name := range tc.expected {
				srcPath := filepath.Join(srcDir, name)
				dstPath := filepath.Join(dstDir, name)

				srcInfo, err := os.Stat(srcPath)
				require.NoError(t, err)

				dstInfo, err := os.Stat(dstPath)
				require.NoError(t, err)

				assert.Equal(t, srcInfo.IsDir(), dstInfo.IsDir(), "directory status should match for path: %s", name)

				if !srcInfo.IsDir() {
					srcData, err := os.ReadFile(srcPath)
					require.NoError(t, err)

					dstData, err := os.ReadFile(dstPath)
					require.NoError(t, err)

					assert.Equal(t, srcData, dstData, "content should match for file: %s", name)
				}
			}

			// if del is true, verify that extra files in the dst directory have been deleted
			if tc.del {
				dstFiles, err := os.ReadDir(dstDir)
				require.NoError(t, err)

				extraFiles := make(map[string]struct{}, len(tc.dstStructure))
				for name := range tc.dstStructure {
					extraFiles[name] = struct{}{}
				}
				for _, name := range tc.expected {
					delete(extraFiles, name)
				}

				for _, fileInfo := range dstFiles {
					_, ok := extraFiles[fileInfo.Name()]
					assert.False(t, ok, "extra file %s should have been deleted", fileInfo.Name())
				}
			}
		})
	}
}

func TestDelete(t *testing.T) {
	testCases := []struct {
		name        string
		recursive   bool
		isDir       bool
		expectError bool
	}{
		{
			name:      "successful delete file with recursive=false",
			isDir:     false,
			recursive: false,
		},
		{
			name:      "successful delete directory with recursive=true",
			isDir:     true,
			recursive: true,
		},
		{
			name:        "failed delete directory with recursive=false",
			isDir:       true,
			recursive:   false,
			expectError: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var remoteFile string
			var err error
			if tc.isDir {
				remoteFile = t.TempDir()

				subFile, e := os.CreateTemp(remoteFile, "subfile")
				require.NoError(t, e)
				subFile.Close()
			} else {
				tempFile, e := os.CreateTemp("", "test")
				require.NoError(t, e)
				tempFile.Close()
				remoteFile = tempFile.Name()
			}

			l := &Local{}
			err = l.Delete(context.Background(), remoteFile, &DeleteOpts{Recursive: tc.recursive})
			if tc.expectError {
				require.Error(t, err, "expected an error")
			} else {
				require.NoError(t, err, "unexpected error")

				_, err := os.Stat(remoteFile)
				assert.True(t, os.IsNotExist(err), "remote file should be deleted")
			}
		})
	}
}

func TestDeleteWithExclude(t *testing.T) {
	type testCase struct {
		name         string
		recursive    bool
		isDir        bool
		srcStructure map[string]bool
		dstStructure map[string]bool
		expectError  bool
		exclude      []string
	}

	testCases := []testCase{
		{
			name:  "successful delete directory with recursive=true and excluded files",
			isDir: true,
			srcStructure: map[string]bool{
				"file1.txt":      false,
				"file2.yaml":     false,
				"file2.toml":     false,
				"dir1/file3.txt": false,
				"dir1/file4.txt": false,
				"dir2/dir3/":     true,
				"dir4/dir5/":     true,
			},
			dstStructure: map[string]bool{
				"file1.txt":      false,
				"file2.yaml":     false,
				"file2.toml":     false,
				"dir1/file3.txt": false,
				"dir2/dir3/":     true,
			},
			recursive: true,
			exclude: []string{
				"file1.txt",
				"file2.*",
				"dir1/file3.txt",
				"dir2/*",
			},
		},
		{
			name:  "successful delete directory with recursive=true and non-existing excluded file",
			isDir: true,
			srcStructure: map[string]bool{
				"file1.txt":      false,
				"dir1/file2.txt": false,
				"dir1/file3.txt": false,
				"dir2/dir3/*":    true,
			},
			dstStructure: map[string]bool{},
			recursive:    true,
			exclude: []string{
				"dir5/file2.txt",
			},
		},
		{
			name:         "successfully delete file with recursive=true and defined exclusion list",
			isDir:        false,
			srcStructure: map[string]bool{},
			dstStructure: map[string]bool{},
			recursive:    true,
			expectError:  false,
			exclude: []string{
				"file1.txt",
			},
		},
		{
			name:  "successful delete with only nested exclusions",
			isDir: true,
			srcStructure: map[string]bool{
				"file1.txt":             false,
				"logs/archive/keep.log": false,
				"logs/archive/drop.log": false,
				"logs/other.log":        false,
				"data/file2.txt":        false,
			},
			dstStructure: map[string]bool{
				"logs/archive/keep.log": false,
			},
			recursive: true,
			exclude: []string{
				"logs/archive/keep.log",
			},
		},
		{
			name:  "successful delete with glob directory exclusion",
			isDir: true,
			srcStructure: map[string]bool{
				"file1.txt":      false,
				"dir1/keep.txt":  false,
				"other/drop.txt": false,
			},
			dstStructure: map[string]bool{
				"dir1/keep.txt": false,
			},
			recursive: true,
			exclude: []string{
				"dir*/*",
			},
		},
		{
			name:  "glob directory exclusion does not protect same-prefix file",
			isDir: true,
			srcStructure: map[string]bool{
				"dir1/keep.txt": false, // directory contents protected by dir*/*
				"dir9.txt":      false, // plain file matching the dir* glob prefix, must be deleted
				"plain.txt":     false,
			},
			dstStructure: map[string]bool{
				"dir1/keep.txt": false,
			},
			recursive: true,
			exclude: []string{
				"dir*/*",
			},
		},
	}

	initTestCase := func(tc testCase) (string, error) {
		if tc.isDir {
			remoteFile, err := os.MkdirTemp("", "test")
			require.NoError(t, err)

			for subPath, isDir := range tc.srcStructure {
				err = os.MkdirAll(filepath.Join(remoteFile, filepath.Dir(subPath)), 0o700)
				if err != nil {
					return "", err
				}

				if !isDir {
					err = os.WriteFile(filepath.Join(remoteFile, subPath), []byte(""), 0o644)
					if err != nil {
						return "", err
					}
				}
			}

			return remoteFile, nil
		}

		require.Empty(t, tc.srcStructure, "structure can be defined for directory only")
		tempFile, e := os.CreateTemp("", "test")
		require.NoError(t, e)
		err := tempFile.Close()
		require.NoError(t, err)

		return tempFile.Name(), nil
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			remoteFile, err := initTestCase(tc)
			require.NoError(t, err, "unable to initialize test case")

			l := &Local{}
			err = l.Delete(context.Background(), remoteFile, &DeleteOpts{Recursive: tc.recursive, Exclude: tc.exclude})
			if tc.expectError { //nolint:nestif // test assertions require nested checks
				require.Error(t, err, "expected an error")
			} else {
				require.NoError(t, err, "unexpected error")

				if len(tc.dstStructure) == 0 {
					_, err := os.Stat(remoteFile)
					assert.True(t, os.IsNotExist(err), "remote file should be deleted")
				} else {
					for src := range tc.srcStructure {
						_, shouldExist := tc.dstStructure[src]
						_, err := os.Stat(filepath.Join(remoteFile, src))
						if shouldExist {
							assert.NoError(t, err, "remote file should not be deleted")
						} else {
							assert.True(t, os.IsNotExist(err), "remote file should be deleted")
						}
					}
				}
			}
		})
	}
}

func TestLocal_UploadMultiGlobMkdir(t *testing.T) {
	srcDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(srcDir, "a.txt"), []byte("a"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(srcDir, "b.txt"), []byte("b"), 0o644))

	// dst directory does not exist yet; with multiple matches it must be created as a directory
	dst := filepath.Join(t.TempDir(), "sub", "dest")
	l := &Local{}
	err := l.Upload(context.Background(), filepath.Join(srcDir, "*.txt"), dst, &UpDownOpts{Mkdir: true})
	require.NoError(t, err)

	assert.FileExists(t, filepath.Join(dst, "a.txt"))
	assert.FileExists(t, filepath.Join(dst, "b.txt"))
}

func TestLocal_UploadForcedOntoItself(t *testing.T) {
	tbl := []struct {
		name, src, dst string
		wantErr        string
	}{
		{name: "glob into its own directory", src: "*.conf", dst: "."},
		{name: "single-match glob into its own directory", src: "a*.conf", dst: ".", wantErr: "is a directory"},
		{name: "single file onto its own path", src: "a.conf", dst: "a.conf"},
		{name: "single file onto a symlink to itself", src: "a.conf", dst: "link.conf"},
		{name: "directory onto itself still fails", src: "*", dst: ".", wantErr: "is a directory"},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, "a.conf"), []byte("aaa"), 0o644))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "b.conf"), []byte("bbb"), 0o644))
			require.NoError(t, os.Symlink(filepath.Join(dir, "a.conf"), filepath.Join(dir, "link.conf")))
			require.NoError(t, os.Mkdir(filepath.Join(dir, "sub"), 0o755))

			l := &Local{}
			err := l.Upload(context.Background(), filepath.Join(dir, tt.src), filepath.Join(dir, tt.dst),
				&UpDownOpts{Force: true})
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
			}

			for name, want := range map[string]string{"a.conf": "aaa", "b.conf": "bbb"} {
				got, err := os.ReadFile(filepath.Join(dir, name))
				require.NoError(t, err)
				assert.Equal(t, want, string(got), "file %s", name)
			}
		})
	}
}

func TestLocal_UploadMkdirKeepsDotDotAfterSymlink(t *testing.T) {
	tbl := []struct {
		name, src, dst, want string
		opts                 *UpDownOpts
	}{
		{name: "single file to a new name", src: "data1.txt", dst: "cur/../bin/out.txt", want: "rel/bin/out.txt",
			opts: &UpDownOpts{Mkdir: true}},
		{name: "one match into an existing directory", src: "data1*.txt", dst: "cur/../sub/in", want: "rel/sub/in/data1.txt",
			opts: &UpDownOpts{Mkdir: true, IntoDir: true}},
		{name: "several matches", src: "data*.txt", dst: "cur/../many", want: "rel/many/data1.txt",
			opts: &UpDownOpts{Mkdir: true}},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			srcDir, root := t.TempDir(), t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(srcDir, "data1.txt"), []byte("one"), 0o644))
			require.NoError(t, os.WriteFile(filepath.Join(srcDir, "data2.txt"), []byte("two"), 0o644))
			require.NoError(t, os.MkdirAll(filepath.Join(root, "rel", "v1"), 0o755))
			require.NoError(t, os.MkdirAll(filepath.Join(root, "rel", "sub", "in"), 0o755))
			require.NoError(t, os.Symlink(filepath.Join(root, "rel", "v1"), filepath.Join(root, "cur")))

			l := &Local{}
			err := l.Upload(context.Background(), filepath.Join(srcDir, tt.src), root+"/"+tt.dst, tt.opts)
			require.NoError(t, err)
			assert.FileExists(t, filepath.Join(root, tt.want))
			entries, err := os.ReadDir(root)
			require.NoError(t, err)
			names := make([]string, 0, len(entries))
			for _, e := range entries {
				names = append(names, e.Name())
			}
			assert.ElementsMatch(t, []string{"cur", "rel"}, names)
		})
	}
}

func TestLocal_UploadRejectsEmptyDst(t *testing.T) {
	for _, mkdir := range []bool{false, true} {
		t.Run(fmt.Sprintf("mkdir=%v", mkdir), func(t *testing.T) {
			srcDir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(srcDir, "spot-empty-dst-1.txt"), []byte("one"), 0o644))
			require.NoError(t, os.WriteFile(filepath.Join(srcDir, "spot-empty-dst-2.txt"), []byte("two"), 0o644))

			l := &Local{}
			err := l.Upload(context.Background(), filepath.Join(srcDir, "spot-empty-dst-*.txt"), "", &UpDownOpts{Mkdir: mkdir})
			require.ErrorContains(t, err, "empty destination")
			assert.NoFileExists(t, "/spot-empty-dst-1.txt")
		})
	}
}

func TestLocal_UploadForcedOntoItselfNotOwned(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can chmod any file")
	}
	src := "/etc/hosts"
	before, err := os.Stat(src)
	require.NoError(t, err)

	l := &Local{}
	require.NoError(t, l.Upload(context.Background(), src, src, &UpDownOpts{Force: true}))

	after, err := os.Stat(src)
	require.NoError(t, err)
	assert.Equal(t, before.Mode(), after.Mode())
	assert.Equal(t, before.Size(), after.Size())
}

func TestLocal_UploadForcedOverwritesSameMetadata(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "a.conf"), filepath.Join(dir, "c.conf")
	require.NoError(t, os.WriteFile(src, []byte("aaa"), 0o644))
	require.NoError(t, os.WriteFile(dst, []byte("ccc"), 0o644))
	srcInfo, err := os.Stat(src)
	require.NoError(t, err)
	require.NoError(t, os.Chtimes(dst, srcInfo.ModTime(), srcInfo.ModTime()))

	l := &Local{}
	require.NoError(t, l.Upload(context.Background(), src, dst, &UpDownOpts{Force: true}))

	got, err := os.ReadFile(dst)
	require.NoError(t, err)
	assert.Equal(t, "aaa", string(got))
}

func TestLocal_UploadDirectorySource(t *testing.T) {
	tbl := []struct {
		name      string
		dstExists bool
		force     bool
	}{
		{name: "existing destination file", dstExists: true},
		{name: "existing destination file, forced", dstExists: true, force: true},
		{name: "no destination file"},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			src := filepath.Join(t.TempDir(), "defaults")
			require.NoError(t, os.Mkdir(src, 0o755))
			dst := filepath.Join(t.TempDir(), "defaults")
			if tt.dstExists {
				require.NoError(t, os.WriteFile(dst, []byte("keep me"), 0o644))
			}

			l := &Local{}
			err := l.Upload(context.Background(), src, dst, &UpDownOpts{Force: tt.force})
			require.ErrorContains(t, err, "is a directory")

			got, err := os.ReadFile(dst)
			if !tt.dstExists {
				assert.True(t, os.IsNotExist(err), "no destination file should be created")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "keep me", string(got))
		})
	}
}

func TestLocal_UploadOneGlobMatchIntoDir(t *testing.T) {
	srcDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(srcDir, "app.conf"), []byte("a"), 0o644))
	l := &Local{}

	t.Run("existing directory", func(t *testing.T) {
		dst := t.TempDir()
		err := l.Upload(context.Background(), filepath.Join(srcDir, "*.conf"), dst, &UpDownOpts{IntoDir: true})
		require.NoError(t, err)
		assert.FileExists(t, filepath.Join(dst, "app.conf"))
	})

	t.Run("existing directory without IntoDir is not entered", func(t *testing.T) {
		dst := t.TempDir()
		err := l.Upload(context.Background(), filepath.Join(srcDir, "*.conf"), dst, nil)
		require.Error(t, err)
		assert.NoFileExists(t, filepath.Join(dst, "app.conf"))
	})

	t.Run("trailing slash", func(t *testing.T) {
		dst := filepath.Join(t.TempDir(), "new") + "/"
		err := l.Upload(context.Background(), filepath.Join(srcDir, "*.conf"), dst, &UpDownOpts{Mkdir: true})
		require.NoError(t, err)
		assert.FileExists(t, filepath.Join(dst, "app.conf"))
	})

	t.Run("new file name is still a rename", func(t *testing.T) {
		dst := filepath.Join(t.TempDir(), "renamed.conf")
		err := l.Upload(context.Background(), filepath.Join(srcDir, "*.conf"), dst, nil)
		require.NoError(t, err)
		assert.FileExists(t, dst)
	})
}

func TestLocal_UploadCanceledContext(t *testing.T) {
	srcDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(srcDir, "a.txt"), []byte("a"), 0o644))

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // already canceled

	l := &Local{}
	err := l.Upload(ctx, filepath.Join(srcDir, "*.txt"), t.TempDir(), &UpDownOpts{Mkdir: true})
	require.ErrorIs(t, err, context.Canceled, "upload should honor a canceled context")
}

func TestLocal_UploadMultiFileCanceled(t *testing.T) {
	srcDir := t.TempDir()
	for _, n := range []string{"a.txt", "b.txt", "c.txt"} {
		require.NoError(t, os.WriteFile(filepath.Join(srcDir, n), []byte(n), 0o644))
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // canceled before the per-file loop runs

	dst := t.TempDir()
	l := &Local{}
	err := l.Upload(ctx, filepath.Join(srcDir, "*.txt"), dst, &UpDownOpts{Mkdir: true})
	require.ErrorIs(t, err, context.Canceled, "multi-file upload should honor a canceled context")

	entries, err := os.ReadDir(dst)
	require.NoError(t, err)
	assert.Empty(t, entries, "no files should be copied once the context is canceled")
}

func TestClose(t *testing.T) {
	l := &Local{}
	err := l.Close()
	assert.NoError(t, err, "unexpected error")
}

func TestLocal_syncSrcToDst_InvalidSrcPath(t *testing.T) {
	l := &Local{}
	src := "non_existent_path"
	dst := t.TempDir()

	_, err := l.syncSrcToDst(context.Background(), src, dst, nil)
	assert.Error(t, err, "expected an error")
}

func TestLocal_SyncDeleteKeepsExcluded(t *testing.T) {
	srcDir, dstDir := t.TempDir(), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(srcDir, "app.conf"), []byte("new"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(dstDir, "data"), 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(dstDir, "logs", "keep"), 0o700))
	for _, name := range []string{"data/users.db", ".env", "logs/keep/a.log", "logs/old.log", "stale.txt"} {
		require.NoError(t, os.WriteFile(filepath.Join(dstDir, name), []byte("x"), 0o600))
	}

	l := &Local{}
	_, err := l.Sync(context.Background(), srcDir, dstDir,
		&SyncOpts{Delete: true, Exclude: []string{"data/*", ".env", "logs/keep"}})
	require.NoError(t, err)

	for _, name := range []string{"app.conf", "data/users.db", ".env", "logs/keep/a.log"} {
		assert.FileExists(t, filepath.Join(dstDir, name))
	}
	assert.NoFileExists(t, filepath.Join(dstDir, "logs", "old.log"))
	assert.NoFileExists(t, filepath.Join(dstDir, "stale.txt"))

	t.Run("dot pattern does not match the destination root", func(t *testing.T) {
		srcDir, dstDir := t.TempDir(), t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(srcDir, "app.conf"), []byte("x"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dstDir, ".env"), []byte("x"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dstDir, "stale.txt"), []byte("x"), 0o600))

		_, err := l.Sync(context.Background(), srcDir, dstDir, &SyncOpts{Delete: true, Exclude: []string{".*"}})
		require.NoError(t, err)
		assert.FileExists(t, filepath.Join(dstDir, "app.conf"))
		assert.FileExists(t, filepath.Join(dstDir, ".env"))
		assert.NoFileExists(t, filepath.Join(dstDir, "stale.txt"))
	})
}

func TestLocal_UnreadableSrcDir(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads any directory")
	}
	setup := func(t *testing.T) (srcDir string) {
		t.Helper()
		srcDir = t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(srcDir, "app.conf"), []byte("x"), 0o600))
		locked := filepath.Join(srcDir, "data")
		require.NoError(t, os.Mkdir(locked, 0o000))
		t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
		return srcDir
	}
	l := &Local{}

	t.Run("sync, excluded", func(t *testing.T) {
		dstDir := t.TempDir()
		copied, err := l.Sync(context.Background(), setup(t), dstDir, &SyncOpts{Exclude: []string{"data/*"}})
		require.NoError(t, err)
		assert.Equal(t, []string{"app.conf"}, copied)
		assert.NoDirExists(t, filepath.Join(dstDir, "data"))
	})

	t.Run("sync, not excluded", func(t *testing.T) {
		_, err := l.Sync(context.Background(), setup(t), t.TempDir(), nil)
		require.ErrorIs(t, err, os.ErrPermission)
	})

	t.Run("delete, excluded", func(t *testing.T) {
		srcDir := setup(t)
		require.NoError(t, l.Delete(context.Background(), srcDir, &DeleteOpts{Recursive: true, Exclude: []string{"data/*"}}))
		assert.DirExists(t, filepath.Join(srcDir, "data"))
		assert.NoFileExists(t, filepath.Join(srcDir, "app.conf"))
	})

	t.Run("delete, excluded by overlapping patterns", func(t *testing.T) {
		srcDir := setup(t)
		opts := &DeleteOpts{Recursive: true, Exclude: []string{"data/*", "*/keep"}}
		require.NoError(t, l.Delete(context.Background(), srcDir, opts))
		assert.DirExists(t, filepath.Join(srcDir, "data"))
		assert.NoFileExists(t, filepath.Join(srcDir, "app.conf"))
	})

	t.Run("remote sync source, excluded", func(t *testing.T) {
		props, err := (&Remote{}).getLocalFilesProperties(setup(t), []string{"data/*"})
		require.NoError(t, err)
		assert.Contains(t, props, "app.conf")
		assert.True(t, props["data"].IsDir)
	})
}

func TestLocal_SyncDeleteUnreadableDir(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads any directory")
	}
	setup := func(t *testing.T) (srcDir, dstDir string) {
		t.Helper()
		srcDir, dstDir = t.TempDir(), t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dstDir, "stale.txt"), []byte("x"), 0o600))
		locked := filepath.Join(dstDir, "data")
		require.NoError(t, os.Mkdir(locked, 0o000))
		t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
		return srcDir, dstDir
	}
	l := &Local{}

	t.Run("excluded", func(t *testing.T) {
		srcDir, dstDir := setup(t)
		_, err := l.Sync(context.Background(), srcDir, dstDir, &SyncOpts{Delete: true, Exclude: []string{"data/*"}})
		require.NoError(t, err)
		assert.DirExists(t, filepath.Join(dstDir, "data"))
		assert.NoFileExists(t, filepath.Join(dstDir, "stale.txt"))
	})

	t.Run("not excluded", func(t *testing.T) {
		srcDir, dstDir := setup(t)
		_, err := l.Sync(context.Background(), srcDir, dstDir, &SyncOpts{Delete: true})
		require.ErrorIs(t, err, os.ErrPermission)
		assert.FileExists(t, filepath.Join(dstDir, "stale.txt"))
	})
}

func TestLocal_removeExtraDstFiles_InvalidDstPath(t *testing.T) {
	l := &Local{}
	src := t.TempDir()

	dst := "non_existent_path"

	err := l.removeExtraDstFiles(context.Background(), src, dst, nil)
	assert.Error(t, err, "expected an error")
}

func TestUpload_SpecialCharacterInPath(t *testing.T) {
	l := &Local{}
	srcFile, err := os.CreateTemp("", "src")
	require.NoError(t, err)
	defer os.Remove(srcFile.Name())

	dstDir := t.TempDir()

	dstFile := filepath.Join(dstDir, "file_with_special_#_character.txt")

	err = l.Upload(context.Background(), srcFile.Name(), dstFile, &UpDownOpts{Mkdir: true})
	require.NoError(t, err, "unexpected error")

	dstContent, err := os.ReadFile(dstFile)
	require.NoError(t, err)
	assert.Empty(t, string(dstContent), "uploaded content should match source content")
}

func TestLocal_UploadChmodX(t *testing.T) {
	l := &Local{}
	isExec := func(t *testing.T, name string) {
		t.Helper()
		fi, err := os.Stat(name)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o755), fi.Mode().Perm())
	}
	newSrc := func(t *testing.T) string {
		src := filepath.Join(t.TempDir(), "run.sh")
		require.NoError(t, os.WriteFile(src, []byte("echo"), 0o644))
		return src
	}

	t.Run("new file", func(t *testing.T) {
		src, dst := newSrc(t), filepath.Join(t.TempDir(), "run.sh")
		require.NoError(t, l.Upload(context.Background(), src, dst, &UpDownOpts{ChmodX: true}))
		isExec(t, dst)
	})

	t.Run("existing file with the same size, time and mode", func(t *testing.T) {
		src, dst := newSrc(t), filepath.Join(t.TempDir(), "run.sh")
		require.NoError(t, l.Upload(context.Background(), src, dst, nil))
		srcInfo, err := os.Stat(src)
		require.NoError(t, err)
		require.NoError(t, os.Chtimes(dst, srcInfo.ModTime(), srcInfo.ModTime()))
		require.NoError(t, l.Upload(context.Background(), src, dst, &UpDownOpts{ChmodX: true}))
		isExec(t, dst)
	})

	t.Run("source onto itself", func(t *testing.T) {
		src := newSrc(t)
		require.NoError(t, l.Upload(context.Background(), src, src, &UpDownOpts{ChmodX: true, Force: true}))
		isExec(t, src)
	})
}

func TestLocal_copyFile(t *testing.T) {
	l := &Local{}

	t.Run("happy path", func(t *testing.T) {
		// create a temporary directory
		tmpDir := t.TempDir()

		src := filepath.Join(tmpDir, "source_file.txt")
		dst := filepath.Join(tmpDir, "destination_file.txt")

		// create a source file
		err := os.WriteFile(src, []byte("content"), 0o644)
		require.NoError(t, err, "creating a source file should not return an error")

		// call copyFile
		err = l.copyFile(src, dst, 0o644)
		require.NoError(t, err, "copying an existing source file should not return an error")

		// check if the destination file was created and has the correct content
		content, err := os.ReadFile(dst)
		require.NoError(t, err, "reading the destination file should not return an error")
		assert.Equal(t, "content", string(content), "destination file content should be the same as the source file")

		// check if the destination file has the same permissions as the source file
		srcInfo, err := os.Stat(src)
		require.NoError(t, err, "getting source file info should not return an error")

		dstInfo, err := os.Stat(dst)
		require.NoError(t, err, "getting destination file info should not return an error")

		assert.Equal(t, srcInfo.Mode(), dstInfo.Mode(), "destination file permissions should be the same as the source file")
	})

	t.Run("nonexistent source file", func(t *testing.T) {
		// create a temporary directory
		tmpDir := t.TempDir()

		src := filepath.Join(tmpDir, "nonexistent_file.txt")
		dst := filepath.Join(tmpDir, "destination_file.txt")

		// call copyFile
		err := l.copyFile(src, dst, 0o644)
		assert.ErrorContains(t, err, "nonexistent_file.txt: no such file or directory",
			"copying a nonexistent source file should return an error")
	})

	t.Run("cannot create destination file", func(t *testing.T) {
		// create a temporary directory
		tmpDir := t.TempDir()

		src := filepath.Join(tmpDir, "source_file.txt")
		dst := filepath.Join(tmpDir, "destination_dir", "destination_file.txt")

		// create a source file
		err := os.WriteFile(src, []byte("content"), 0o644)
		require.NoError(t, err, "creating a source file should not return an error")

		err = l.copyFile(src, dst, 0o644)
		assert.ErrorContains(t, err, "destination_file.txt: no such file or directory",
			"creating a destination file in a nonexistent directory should return an error")
	})

	t.Run("error during chmod", func(t *testing.T) {
		// create a temporary directory
		tmpDir := t.TempDir()

		src := filepath.Join(tmpDir, "source_file.txt")
		dst := filepath.Join(tmpDir, "destination_file.txt")

		// create a source file
		err := os.WriteFile(src, []byte("content"), 0o644)
		require.NoError(t, err, "creating a source file should not return an error")

		// call copyFile
		err = l.copyFile(src, dst, 0o644)
		require.NoError(t, err, "copying an existing source file should not return an error")

		// remove write permission from the destination file
		err = os.Chmod(dst, 0o444)
		require.NoError(t, err, "changing permissions of the destination file should not return an error")

		// call copyFile again
		err = l.copyFile(src, dst, 0o644)
		assert.ErrorContains(t, err, "destination_file.txt: permission denied",
			"copying to a read-only destination file should return an error")
	})
}

func TestSyncSrcToDst_UnhappyPath(t *testing.T) {
	l := &Local{}

	t.Run("context canceled", func(t *testing.T) {
		tmpSrcDir := t.TempDir()

		tmpDstDir := t.TempDir()

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		_, err := l.syncSrcToDst(ctx, tmpSrcDir, tmpDstDir, nil)
		assert.Error(t, err, "syncSrcToDst should return an error when the context is canceled")
	})

	t.Run("error while walking source directory", func(t *testing.T) {
		invalidSrcPath := "invalid-src-path"
		tmpDstDir := t.TempDir()

		_, err := l.syncSrcToDst(context.Background(), invalidSrcPath, tmpDstDir, nil)
		assert.Error(t, err, "syncSrcToDst should return an error when there's an error while walking the source directory")
	})
}
