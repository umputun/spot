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

	"github.com/go-pkgz/fileutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	"golang.org/x/crypto/ssh/knownhosts"
)

func TestExecuter_UploadAndDownload(t *testing.T) {
	ctx := context.Background()
	hostAndPort, teardown := startTestContainer(t)
	defer teardown()

	c, err := NewConnector("testdata/test_ssh_key", time.Second*10, MakeLogs(true, false, nil))
	require.NoError(t, err)

	sess, err := c.Connect(ctx, hostAndPort, "h1", "test")
	require.NoError(t, err)
	defer sess.Close()

	err = sess.Upload(ctx, "testdata/data1.txt", "/tmp/blah/data1.txt", &UpDownOpts{Mkdir: true})
	require.NoError(t, err)

	tmpFile, err := fileutils.TempFileName("", "data1.txt")
	require.NoError(t, err)
	defer os.RemoveAll(tmpFile)
	err = sess.Download(ctx, "/tmp/blah/data1.txt", tmpFile, &UpDownOpts{Mkdir: true})
	require.NoError(t, err)
	assert.FileExists(t, tmpFile)
	exp, err := os.ReadFile("testdata/data1.txt")
	require.NoError(t, err)
	act, err := os.ReadFile(tmpFile)
	require.NoError(t, err)
	assert.Equal(t, string(exp), string(act))
}

func TestExecuter_DownloadWithForce(t *testing.T) {
	ctx := context.Background()
	hostAndPort, teardown := startTestContainer(t)
	defer teardown()

	c, err := NewConnector("testdata/test_ssh_key", time.Second*10, MakeLogs(true, false, nil))
	require.NoError(t, err)

	sess, err := c.Connect(ctx, hostAndPort, "h1", "test")
	require.NoError(t, err)
	defer sess.Close()

	// upload a test file first
	err = sess.Upload(ctx, "testdata/data1.txt", "/tmp/test_force.txt", &UpDownOpts{Mkdir: true})
	require.NoError(t, err)

	tmpFile, err := fileutils.TempFileName("", "test_force.txt")
	require.NoError(t, err)
	defer os.RemoveAll(tmpFile)

	// first download - this establishes the baseline with matching size/modtime
	err = sess.Download(ctx, "/tmp/test_force.txt", tmpFile, &UpDownOpts{})
	require.NoError(t, err)

	// get file info after first download
	fi1, err := os.Stat(tmpFile)
	require.NoError(t, err)
	modTime1 := fi1.ModTime()

	// now the local and remote files have the same size and similar modtime
	// download again without force - should skip because files match
	buff := bytes.NewBuffer(nil)
	log.SetOutput(buff)
	err = sess.Download(ctx, "/tmp/test_force.txt", tmpFile, &UpDownOpts{Force: false})
	require.NoError(t, err)
	logs := buff.String()
	assert.Contains(t, logs, "up-to-date, skipping download", "should skip download when files match and force=false")

	// check that file wasn't modified (same modtime)
	fi2, err := os.Stat(tmpFile)
	require.NoError(t, err)
	assert.Equal(t, modTime1, fi2.ModTime(), "file should not be modified when force=false and content matches")

	// download again with force - should overwrite even though files match
	log.SetOutput(os.Stderr) // restore normal logging
	err = sess.Download(ctx, "/tmp/test_force.txt", tmpFile, &UpDownOpts{Force: true})
	require.NoError(t, err)

	// with force=true, file will be rewritten even if content matches
	// we verify this worked by checking the content is still correct below

	// verify content is still correct
	exp, err := os.ReadFile("testdata/data1.txt")
	require.NoError(t, err)
	act, err := os.ReadFile(tmpFile)
	require.NoError(t, err)
	assert.Equal(t, string(exp), string(act))
}

func TestExecuter_UploadGlobAndDownload(t *testing.T) {
	ctx := context.Background()
	hostAndPort, teardown := startTestContainer(t)
	defer teardown()

	c, err := NewConnector("testdata/test_ssh_key", time.Second*10, MakeLogs(true, false, nil))
	require.NoError(t, err)

	sess, err := c.Connect(ctx, hostAndPort, "h1", "test")
	require.NoError(t, err)
	defer sess.Close()

	err = sess.Upload(ctx, "testdata/data*.txt", "/tmp/blah", &UpDownOpts{Mkdir: true, Exclude: []string{"data3.txt"}})
	require.NoError(t, err)

	{
		tmpFile, err := fileutils.TempFileName("", "data1.txt")
		require.NoError(t, err)
		defer os.RemoveAll(tmpFile)
		err = sess.Download(ctx, "/tmp/blah/data1.txt", tmpFile, &UpDownOpts{Mkdir: true})
		require.NoError(t, err)
		assert.FileExists(t, tmpFile)
		exp, err := os.ReadFile("testdata/data1.txt")
		require.NoError(t, err)
		act, err := os.ReadFile(tmpFile)
		require.NoError(t, err)
		assert.Equal(t, string(exp), string(act))
	}
	{
		tmpFile, err := fileutils.TempFileName("", "data2.txt")
		require.NoError(t, err)
		defer os.RemoveAll(tmpFile)
		err = sess.Download(ctx, "/tmp/blah/data2.txt", tmpFile, &UpDownOpts{Mkdir: true})
		require.NoError(t, err)
		assert.FileExists(t, tmpFile)
		exp, err := os.ReadFile("testdata/data2.txt")
		require.NoError(t, err)
		act, err := os.ReadFile(tmpFile)
		require.NoError(t, err)
		assert.Equal(t, string(exp), string(act))
	}
	{
		tmpDir := t.TempDir()
		err = sess.Download(ctx, "/tmp/blah/data*.txt", tmpDir, &UpDownOpts{Mkdir: true, Exclude: []string{"data2.txt"}})
		require.NoError(t, err)
		assert.FileExists(t, filepath.Join(tmpDir, "data1.txt"))
		exp, err := os.ReadFile("testdata/data1.txt")
		require.NoError(t, err)
		act, err := os.ReadFile(filepath.Join(tmpDir, "data1.txt"))
		require.NoError(t, err)
		assert.Equal(t, string(exp), string(act))
		assert.NoFileExists(t, filepath.Join(tmpDir, "data2.txt"), "remote file should be downloaded")
		assert.NoFileExists(t, filepath.Join(tmpDir, "data3.txt"), "remote file should be downloaded")
	}
}

func TestExecuter_UploadGlobExcludeDirectory(t *testing.T) {
	ctx := context.Background()
	hostAndPort, teardown := startTestContainer(t)
	defer teardown()

	c, err := NewConnector("testdata/test_ssh_key", time.Second*10, MakeLogs(true, false, nil))
	require.NoError(t, err)
	sess, err := c.Connect(ctx, hostAndPort, "h1", "test")
	require.NoError(t, err)
	defer sess.Close()

	// local source with a file and a subdirectory; the glob matches both
	srcDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(srcDir, "keep.txt"), []byte("keep"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(srcDir, "subdir"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(srcDir, "subdir", "inner.txt"), []byte("inner"), 0o644))

	// excluding the matched directory must skip it instead of feeding it into sftpUpload and failing
	err = sess.Upload(ctx, filepath.Join(srcDir, "*"), "/tmp/globex", &UpDownOpts{Mkdir: true, Exclude: []string{"subdir/*"}})
	require.NoError(t, err)

	out, e := sess.Run(ctx, "ls -1 /tmp/globex", nil)
	require.NoError(t, e)
	assert.Contains(t, out, "keep.txt", out)
	assert.NotContains(t, out, "subdir", "excluded directory should not be uploaded")
}

func TestExecuter_DownloadGlobExcludeDirectory(t *testing.T) {
	ctx := context.Background()
	hostAndPort, teardown := startTestContainer(t)
	defer teardown()

	c, err := NewConnector("testdata/test_ssh_key", time.Second*10, MakeLogs(true, false, nil))
	require.NoError(t, err)
	sess, err := c.Connect(ctx, hostAndPort, "h1", "test")
	require.NoError(t, err)
	defer sess.Close()

	// remote source with a file and a subdirectory; the glob matches both
	_, e := sess.Run(ctx, "mkdir -p /tmp/dlex/subdir && echo keep > /tmp/dlex/keep.txt && echo inner > /tmp/dlex/subdir/inner.txt",
		nil)
	require.NoError(t, e)

	// excluding the matched directory must skip it instead of feeding it into sftpDownload and failing
	dstDir := t.TempDir()
	err = sess.Download(ctx, "/tmp/dlex/*", dstDir, &UpDownOpts{Mkdir: true, Exclude: []string{"subdir/*"}})
	require.NoError(t, err)

	assert.FileExists(t, filepath.Join(dstDir, "keep.txt"))
	_, statErr := os.Stat(filepath.Join(dstDir, "subdir"))
	assert.True(t, os.IsNotExist(statErr), "excluded directory should not be downloaded at all")
}

func TestExecuter_Upload_FailedSourceNotFound(t *testing.T) {
	ctx := t.Context()
	hostAndPort, teardown := startTestContainer(t)
	defer teardown()

	c, err := NewConnector("testdata/test_ssh_key", time.Second*10, MakeLogs(true, false, nil))
	require.NoError(t, err)
	sess, err := c.Connect(ctx, hostAndPort, "h1", "test")
	require.NoError(t, err)
	defer sess.Close()

	err = sess.Upload(ctx, "testdata/data-not-found.txt", "/tmp/blah/data.txt", &UpDownOpts{Mkdir: true})
	require.EqualError(t, err, "source file \"testdata/data-not-found.txt\" not found")
}

func TestExecuter_Upload_FailedNoRemoteDir(t *testing.T) {
	ctx := t.Context()
	hostAndPort, teardown := startTestContainer(t)
	defer teardown()

	c, err := NewConnector("testdata/test_ssh_key", time.Second*10, MakeLogs(true, false, nil))
	require.NoError(t, err)
	sess, err := c.Connect(ctx, hostAndPort, "h1", "test")
	require.NoError(t, err)
	defer sess.Close()

	err = sess.Upload(ctx, "testdata/data1.txt", "/tmp/blah/data1.txt", nil)
	require.EqualError(t, err, `failed to create remote file "/tmp/blah/data1.txt": file does not exist`)
}

func TestExecuter_Upload_CantMakeRemoteDir(t *testing.T) {
	ctx := t.Context()
	hostAndPort, teardown := startTestContainer(t)
	defer teardown()

	c, err := NewConnector("testdata/test_ssh_key", time.Second*10, MakeLogs(true, false, nil))
	require.NoError(t, err)
	sess, err := c.Connect(ctx, hostAndPort, "h1", "test")
	require.NoError(t, err)
	defer sess.Close()

	err = sess.Upload(ctx, "testdata/data1.txt", "/dev/blah/data1.txt", &UpDownOpts{Mkdir: true})
	require.EqualError(t, err, `failed to create remote directory "/dev/blah": permission denied`)
}

func TestExecuter_Upload_Canceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hostAndPort, teardown := startTestContainer(t)
	defer teardown()

	c, err := NewConnector("testdata/test_ssh_key", time.Second*10, MakeLogs(true, false, nil))
	require.NoError(t, err)
	sess, err := c.Connect(ctx, hostAndPort, "h1", "test")
	require.NoError(t, err)
	defer sess.Close()

	cancel()
	err = sess.Upload(ctx, "testdata/data1.txt", "/tmp/blah/data1.txt", &UpDownOpts{Mkdir: true})
	require.EqualError(t, err, `failed to copy file "/tmp/blah/data1.txt": context canceled`)
}

func TestExecuter_UploadCanceledWithoutMkdir(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hostAndPort, teardown := startTestContainer(t)
	defer teardown()

	c, err := NewConnector("testdata/test_ssh_key", time.Second*10, MakeLogs(true, false, nil))
	require.NoError(t, err)
	sess, err := c.Connect(ctx, hostAndPort, "h1", "test")
	require.NoError(t, err)
	defer sess.Close()

	cancel()

	err = sess.Upload(ctx, "testdata/data1.txt", "/tmp/data1.txt", nil)
	require.EqualError(t, err, "failed to copy file \"/tmp/data1.txt\": context canceled")
}

func TestExecuter_TransferCancellation(t *testing.T) {
	ctx := context.Background()
	hostAndPort, teardown := startTestContainer(t)
	defer teardown()

	c, err := NewConnector("testdata/test_ssh_key", time.Second*10, MakeLogs(true, false, nil))
	require.NoError(t, err)
	sess, err := c.Connect(ctx, hostAndPort, "h1", "test")
	require.NoError(t, err)
	defer sess.Close()

	t.Run("upload aborts mid-transfer, never hangs", func(t *testing.T) {
		// large enough that the transfer is still in flight when we cancel shortly after starting
		big := filepath.Join(t.TempDir(), "big.bin")
		require.NoError(t, os.WriteFile(big, make([]byte, 16*1024*1024), 0o644))

		upCtx, cancel := context.WithCancel(ctx)
		time.AfterFunc(15*time.Millisecond, cancel)

		done := make(chan error, 1)
		go func() { done <- sess.Upload(upCtx, big, "/tmp/big.bin", &UpDownOpts{Mkdir: true}) }()

		select {
		case err := <-done:
			t.Logf("upload returned after cancel: %v", err)
		case <-time.After(30 * time.Second):
			t.Fatal("upload did not return after cancellation - transfer was not aborted")
		}
	})

	t.Run("canceled download preserves the existing file", func(t *testing.T) {
		// a remote file large enough that the copy is still in flight when the (already canceled) select runs
		_, e := sess.Run(ctx, "head -c 16777216 /dev/zero > /tmp/big.remote", nil)
		require.NoError(t, e)

		// an existing local file with known content that a canceled overwrite must not destroy
		dst := filepath.Join(t.TempDir(), "dest.bin")
		orig := []byte("original important content that must survive a canceled download")
		require.NoError(t, os.WriteFile(dst, orig, 0o644))

		dlCtx, cancel := context.WithCancel(ctx)
		cancel() // canceled before the copy can complete

		err := sess.Download(dlCtx, "/tmp/big.remote", dst, &UpDownOpts{Force: true})
		require.Error(t, err, "canceled download should return an error")

		got, rerr := os.ReadFile(dst)
		require.NoError(t, rerr)
		assert.Equal(t, orig, got, "canceled download must leave the existing file intact, not truncated")

		entries, rerr := os.ReadDir(filepath.Dir(dst))
		require.NoError(t, rerr)
		for _, en := range entries {
			assert.NotContains(t, en.Name(), ".spot-", "no temp download file should be left behind")
		}
	})
}

func TestUpload_UploadOverwriteWithAndWithoutForce(t *testing.T) {
	ctx := context.Background()
	hostAndPort, teardown := startTestContainer(t)
	defer teardown()

	c, err := NewConnector("testdata/test_ssh_key", time.Second*10, MakeLogs(true, false, nil))
	require.NoError(t, err)

	sess, err := c.Connect(ctx, hostAndPort, "h1", "test")
	require.NoError(t, err)
	defer sess.Close()

	wr := &bytes.Buffer{}
	log.SetOutput(io.MultiWriter(wr, os.Stdout))

	// first upload
	err = sess.Upload(ctx, "testdata/data1.txt", "testdata/data2.txt", &UpDownOpts{Mkdir: true})
	require.NoError(t, err)
	assert.NotContains(t, wr.String(), " skipping upload")
	wr.Reset()

	// attempt to upload again without force
	err = sess.Upload(ctx, "testdata/data1.txt", "testdata/data2.txt", &UpDownOpts{Mkdir: true})
	require.NoError(t, err)
	assert.Contains(t, wr.String(), "remote file testdata/data2.txt identical to local file testdata/data1.txt, skipping upload")
	wr.Reset()

	// attempt to upload again with force
	err = sess.Upload(ctx, "testdata/data1.txt", "testdata/data2.txt", &UpDownOpts{Mkdir: true, Force: true})
	require.NoError(t, err)
	assert.NotContains(t, wr.String(), "skipping upload")
}

func TestExecuter_ConnectCanceled(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond*100)
	defer cancel()
	hostAndPort, teardown := startTestContainer(t)
	defer teardown()

	c, err := NewConnector("testdata/test_ssh_key", time.Second*10, MakeLogs(true, false, nil))
	require.NoError(t, err)
	_, err = c.Connect(ctx, hostAndPort, "h1", "test")
	assert.ErrorContains(t, err, "failed to dial: dial tcp: lookup localhost: i/o timeout")
}

func TestExecuter_Run(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second*10)
	defer cancel()
	hostAndPort, teardown := startTestContainer(t)
	defer teardown()

	logs := MakeLogs(true, false, nil)
	c, err := NewConnector("testdata/test_ssh_key", time.Second*10, logs)
	require.NoError(t, err)
	sess, err := c.Connect(ctx, hostAndPort, "h1", "test")
	require.NoError(t, err)
	defer sess.Close()

	t.Run("single line out", func(t *testing.T) {
		out, e := sess.Run(ctx, "sh -c 'echo hello world'", nil)
		require.NoError(t, e)
		assert.Equal(t, []string{"hello world"}, out)
	})

	t.Run("multi line out", func(t *testing.T) {
		err = sess.Upload(ctx, "testdata/data1.txt", "/tmp/st/data1.txt", &UpDownOpts{Mkdir: true})
		require.NoError(t, err)
		err = sess.Upload(ctx, "testdata/data2.txt", "/tmp/st/data2.txt", &UpDownOpts{Mkdir: true})
		require.NoError(t, err)

		out, err := sess.Run(ctx, "ls -1 /tmp/st", nil)
		require.NoError(t, err)
		t.Logf("out: %v", out)
		assert.Len(t, out, 2)
		assert.Equal(t, "data1.txt", out[0])
		assert.Equal(t, "data2.txt", out[1])
	})

	t.Run("blank lines and crlf preserved as local does", func(t *testing.T) {
		out, e := sess.Run(ctx, "sh -c 'printf \"line1\\n\\nline2\\r\\n\"'", nil)
		require.NoError(t, e)
		assert.Equal(t, []string{"line1", "", "line2"}, out)
	})

	t.Run("find out", func(t *testing.T) {
		cmd := fmt.Sprintf("find %s -type f -exec stat -c '%%n:%%s' {} \\;", "/tmp/")
		out, e := sess.Run(ctx, cmd, nil)
		require.NoError(t, e)
		slices.Sort(out)
		assert.Equal(t, []string{"/tmp/st/data1.txt:13", "/tmp/st/data2.txt:13"}, out)
	})

	t.Run("with secrets", func(t *testing.T) {

		capturedStdout := captureStdOut(t, func() {
			c, err := NewConnector("testdata/test_ssh_key", time.Second*10, MakeLogs(true, false, []string{"data2"}))
			require.NoError(t, err)
			session, err := c.Connect(ctx, hostAndPort, "h1", "test")
			require.NoError(t, err)
			defer session.Close()

			err = session.Upload(ctx, "testdata/data1.txt", "/tmp/st/data1.txt", &UpDownOpts{Mkdir: true})
			require.NoError(t, err)
			err = session.Upload(ctx, "testdata/data2.txt", "/tmp/st/data2.txt", &UpDownOpts{Mkdir: true})
			require.NoError(t, err)

			cmd := fmt.Sprintf("find %s -type f -exec stat -c '%%n:%%s' {} \\;", "/tmp/")
			out, e := session.Run(ctx, cmd, nil)
			require.NoError(t, e)
			t.Logf("out: %v", out)
			slices.Sort(out)
			assert.Equal(t, []string{"/tmp/st/data1.txt:13", "/tmp/st/data2.txt:13"}, out)
		})

		t.Logf("capturedStdout: %s", capturedStdout)
		assert.NotContains(t, capturedStdout, "data2", "captured stdout should not contain secrets")
		assert.Contains(t, capturedStdout, "****", "captured stdout should contain masked secrets")
	})

	t.Run("command failed", func(t *testing.T) {
		_, err := sess.Run(ctx, "sh -c 'exit 1'", nil)
		assert.ErrorContains(t, err, "failed to run command on remote server")
	})

	t.Run("ctx canceled", func(t *testing.T) {
		ctxCancel, cancel := context.WithCancel(ctx)
		cancel()
		_, err := sess.Run(ctxCancel, "sh -c 'echo hello world'", nil)
		assert.ErrorContains(t, err, "context canceled")
	})

}

func TestExecuter_Sync(t *testing.T) {
	ctx := context.Background()
	hostAndPort, teardown := startTestContainer(t)
	defer teardown()

	c, err := NewConnector("testdata/test_ssh_key", time.Second*10, MakeLogs(true, false, nil))
	require.NoError(t, err)
	sess, err := c.Connect(ctx, hostAndPort, "h1", "test")
	require.NoError(t, err)
	defer sess.Close()

	t.Run("sync", func(t *testing.T) {
		res, e := sess.Sync(ctx, "testdata/sync", "/tmp/sync.dest", &SyncOpts{Delete: true})
		require.NoError(t, e)
		slices.Sort(res)
		assert.Equal(t, []string{"d1/file11.txt", "file1.txt", "file2.txt"}, res)
		out, e := sess.Run(ctx, "find /tmp/sync.dest -type f -exec stat -c '%s %n' {} \\;", nil)
		require.NoError(t, e)
		slices.Sort(out)
		assert.Equal(t, []string{"17 /tmp/sync.dest/d1/file11.txt", "185 /tmp/sync.dest/file1.txt", "61 /tmp/sync.dest/file2.txt"}, out)

		res, e = sess.Sync(ctx, "testdata/sync", "/tmp/sync.dest", &SyncOpts{Delete: true})
		require.NoError(t, e)
		assert.Empty(t, res, "no files should be synced")
	})

	t.Run("sync no src", func(t *testing.T) {
		_, err = sess.Sync(ctx, "/tmp/no-such-place", "/tmp/sync.dest", &SyncOpts{Delete: true})
		require.EqualError(t, err, "failed to get local files properties for /tmp/no-such-place: failed to walk local directory"+
			" /tmp/no-such-place: lstat /tmp/no-such-place: no such file or directory")
	})

	t.Run("sync with empty dir on remote to delete", func(t *testing.T) {
		_, e := sess.Run(ctx, "mkdir -p /tmp/sync.dest2/empty", nil)
		require.NoError(t, e)
		res, e := sess.Sync(ctx, "testdata/sync", "/tmp/sync.dest2", &SyncOpts{Delete: true})
		require.NoError(t, e)
		slices.Sort(res)
		assert.Equal(t, []string{"d1/file11.txt", "file1.txt", "file2.txt"}, res)
		out, e := sess.Run(ctx, "find /tmp/sync.dest2 -type f -exec stat -c '%s %n' {} \\;", nil)
		require.NoError(t, e)
		slices.Sort(out)
		assert.Equal(t, []string{"17 /tmp/sync.dest2/d1/file11.txt", "185 /tmp/sync.dest2/file1.txt", "61 /tmp/sync.dest2/file2.txt"}, out)
	})

	t.Run("sync with non-empty dir on remote to delete", func(t *testing.T) {
		_, e := sess.Run(ctx, "mkdir -p /tmp/sync.dest3/empty", nil)
		require.NoError(t, e)
		_, e = sess.Run(ctx, "touch /tmp/sync.dest3/empty/afile1.txt", nil)
		require.NoError(t, e)
		res, e := sess.Sync(ctx, "testdata/sync", "/tmp/sync.dest3", &SyncOpts{Delete: true})
		require.NoError(t, e)
		slices.Sort(res)
		assert.Equal(t, []string{"d1/file11.txt", "file1.txt", "file2.txt"}, res)
		out, e := sess.Run(ctx, "find /tmp/sync.dest3 -type f -exec stat -c '%s %n' {} \\;", nil)
		require.NoError(t, e)
		slices.Sort(out)
		assert.Equal(t, []string{"17 /tmp/sync.dest3/d1/file11.txt", "185 /tmp/sync.dest3/file1.txt", "61 /tmp/sync.dest3/file2.txt"}, out)
	})

	t.Run("sync  with non-empty dir on remote to keep", func(t *testing.T) {
		_, e := sess.Run(ctx, "mkdir -p /tmp/sync.dest4/empty", nil)
		require.NoError(t, e)
		_, e = sess.Run(ctx, "touch /tmp/sync.dest4/empty/afile1.txt", nil)
		require.NoError(t, e)
		res, e := sess.Sync(ctx, "testdata/sync", "/tmp/sync.dest4", nil)
		require.NoError(t, e)
		slices.Sort(res)
		assert.Equal(t, []string{"d1/file11.txt", "file1.txt", "file2.txt"}, res)
		out, e := sess.Run(ctx, "find /tmp/sync.dest4 -type f -exec stat -c '%s %n' {} \\;", nil)
		require.NoError(t, e)
		slices.Sort(out)
		assert.Equal(t, []string{"0 /tmp/sync.dest4/empty/afile1.txt", "17 /tmp/sync.dest4/d1/file11.txt",
			"185 /tmp/sync.dest4/file1.txt", "61 /tmp/sync.dest4/file2.txt"}, out)
	})
}

func TestExecuter_Delete(t *testing.T) {
	ctx := context.Background()
	hostAndPort, teardown := startTestContainer(t)
	defer teardown()

	c, err := NewConnector("testdata/test_ssh_key", time.Second*10, MakeLogs(true, false, nil))
	require.NoError(t, err)
	sess, err := c.Connect(ctx, hostAndPort, "h1", "test")
	require.NoError(t, err)
	defer sess.Close()

	res, err := sess.Sync(ctx, "testdata/sync", "/tmp/sync.dest", &SyncOpts{Delete: true})
	require.NoError(t, err)
	slices.Sort(res)
	assert.Equal(t, []string{"d1/file11.txt", "file1.txt", "file2.txt"}, res)

	t.Run("delete file", func(t *testing.T) {
		err = sess.Delete(ctx, "/tmp/sync.dest/file1.txt", nil)
		require.NoError(t, err)
		out, e := sess.Run(ctx, "ls -1 /tmp/sync.dest", nil)
		require.NoError(t, e)
		assert.Equal(t, []string{"d1", "file2.txt"}, out)
	})

	t.Run("delete dir non-recursive", func(t *testing.T) {
		err = sess.Delete(ctx, "/tmp/sync.dest", nil)
		require.Error(t, err)
	})

	t.Run("delete dir", func(t *testing.T) {
		err = sess.Delete(ctx, "/tmp/sync.dest", &DeleteOpts{Recursive: true})
		require.NoError(t, err)
		out, e := sess.Run(ctx, "ls -1 /tmp/", nil)
		require.NoError(t, e)
		assert.NotContains(t, out, "file2.txt", out)
	})

	t.Run("delete empty dir", func(t *testing.T) {
		_, err = sess.Run(ctx, "mkdir -p /tmp/sync.dest/empty", nil)
		require.NoError(t, err)
		out, e := sess.Run(ctx, "ls -1 /tmp/sync.dest", nil)
		require.NoError(t, e)
		assert.Contains(t, out, "empty", out)
		err = sess.Delete(ctx, "/tmp/sync.dest/empty", nil)
		require.NoError(t, err)
		out, e = sess.Run(ctx, "ls -1 /tmp/sync.dest", nil)
		require.NoError(t, e)
		assert.NotContains(t, out, "empty", out)
	})

	t.Run("delete dir recursive without exclude does not warn", func(t *testing.T) {
		_, err = sess.Run(ctx, "mkdir -p /tmp/nowarn/sub && touch /tmp/nowarn/a /tmp/nowarn/sub/b", nil)
		require.NoError(t, err)

		buff := bytes.NewBuffer(nil)
		log.SetOutput(buff)
		defer log.SetOutput(os.Stderr)

		err = sess.Delete(ctx, "/tmp/nowarn", &DeleteOpts{Recursive: true})
		require.NoError(t, err)
		assert.NotContains(t, buff.String(), "no exclude pattern matched",
			"exclude-free recursive delete should not warn")
	})

	t.Run("delete no-such-file", func(t *testing.T) {
		err = sess.Delete(ctx, "/tmp/sync.dest/no-such-file", nil)
		assert.NoError(t, err)
	})

	t.Run("delete no-such-dir", func(t *testing.T) {
		err = sess.Delete(ctx, "/tmp/sync.dest/no-such-dir", &DeleteOpts{Recursive: true})
		assert.NoError(t, err)
	})
}

func TestExecuter_DeleteWithExclude(t *testing.T) {
	ctx := context.Background()
	hostAndPort, teardown := startTestContainer(t)
	defer teardown()

	c, err := NewConnector("testdata/test_ssh_key", time.Second*10, MakeLogs(true, false, nil))
	require.NoError(t, err)
	sess, err := c.Connect(ctx, hostAndPort, "h1", "test")
	require.NoError(t, err)
	defer sess.Close()

	res, err := sess.Sync(ctx, "testdata/delete", "/tmp/delete.dest", &SyncOpts{Delete: true})
	require.NoError(t, err)
	slices.Sort(res)
	assert.Equal(t, []string{"d1/file11.txt", "d1/file12.txt", "d2/file21.txt", "d2/file22.txt", "file1.txt", "file2.txt", "file3.txt"}, res)

	t.Run("delete dir with excluded files", func(t *testing.T) {
		err = sess.Delete(ctx, "/tmp/delete.dest", &DeleteOpts{Recursive: true, Exclude: []string{"file2.*", "d1/*", "d2/file21.txt"}})
		require.NoError(t, err)
		out, e := sess.Run(ctx, "ls -1 /tmp/", nil)
		require.NoError(t, e)
		assert.Contains(t, out, "delete.dest", out)

		out, e = sess.Run(ctx, "ls -1 /tmp/delete.dest", nil)
		require.NoError(t, e)
		assert.Contains(t, out, "d1", out)
		assert.Contains(t, out, "d2", out)
		assert.Contains(t, out, "file2.txt", out)
		assert.NotContains(t, out, "file3.txt", out)

		out, e = sess.Run(ctx, "ls -1 /tmp/delete.dest/d1", nil)
		require.NoError(t, e)
		assert.Contains(t, out, "file12.txt", out)

		out, e = sess.Run(ctx, "ls -1 /tmp/delete.dest/d2", nil)
		require.NoError(t, e)
		assert.Contains(t, out, "file21.txt", out)
		assert.NotContains(t, out, "file22.txt", out)
	})

	t.Run("exclude matching nothing warns and removes tree", func(t *testing.T) {
		_, err = sess.Run(ctx, "mkdir -p /tmp/warn.dest && touch /tmp/warn.dest/a /tmp/warn.dest/b", nil)
		require.NoError(t, err)

		buff := bytes.NewBuffer(nil)
		log.SetOutput(buff)
		defer log.SetOutput(os.Stderr)

		err = sess.Delete(ctx, "/tmp/warn.dest", &DeleteOpts{Recursive: true, Exclude: []string{"no-such-file"}})
		require.NoError(t, err)
		assert.Contains(t, buff.String(), "no exclude pattern matched", "a non-matching exclude should warn")
		out, e := sess.Run(ctx, "ls -1 /tmp/", nil)
		require.NoError(t, e)
		assert.NotContains(t, out, "warn.dest", "tree should be removed when exclude matches nothing")
	})
}

func TestRemote_CloseNoSession(t *testing.T) {
	sess := &Remote{}
	err := sess.Close()
	assert.NoError(t, err)
}

func TestRemote_HostVerified(t *testing.T) {
	hostKey := hostSigner(t, "ed25519")
	addr := startTestSSHServer(t, hostKey)
	c, err := NewConnector(writeKey(t, t.TempDir(), "key", genEd25519(t), "", false), 10*time.Second, MakeLogs(true, false, nil))
	require.NoError(t, err)

	sess, err := c.Connect(t.Context(), addr, "h1", "test")
	require.NoError(t, err)
	defer sess.Close()
	assert.False(t, sess.HostVerified())

	c, err = c.WithKnownHosts(writeKnownHosts(t, knownhosts.Line([]string{addr}, hostKey.PublicKey())))
	require.NoError(t, err)
	verified, err := c.Connect(t.Context(), addr, "h1", "test")
	require.NoError(t, err)
	defer verified.Close()
	assert.True(t, verified.HostVerified())
	assert.False(t, sess.HostVerified())
}

func TestExecuter_findUnmatchedFiles(t *testing.T) {
	tbl := []struct {
		name    string
		local   map[string]fileProperties
		remote  map[string]fileProperties
		exclude []string
		updated []string
		deleted []string
	}{
		{
			name: "all files match",
			local: map[string]fileProperties{
				"file1": {Size: 100, Time: time.Unix(0, 0)},
				"file2": {Size: 200, Time: time.Unix(0, 0)},
			},
			remote: map[string]fileProperties{
				"file1": {Size: 100, Time: time.Unix(0, 0)},
				"file2": {Size: 200, Time: time.Unix(0, 0)},
			},
			updated: []string{},
			deleted: []string{},
		},
		{
			name: "some files match",
			local: map[string]fileProperties{
				"file1": {Size: 100, Time: time.Unix(0, 0)},
				"file2": {Size: 200, Time: time.Unix(0, 0)},
			},
			remote: map[string]fileProperties{
				"file1": {Size: 100, Time: time.Unix(0, 0)},
				"file2": {Size: 200, Time: time.Unix(1, 1)},
			},
			updated: []string{"file2"},
			deleted: []string{},
		},
		{
			name: "no files match",
			local: map[string]fileProperties{
				"file1": {Size: 100, Time: time.Unix(0, 0)},
				"file2": {Size: 200, Time: time.Unix(0, 0)},
			},
			remote: map[string]fileProperties{
				"file1": {Size: 100, Time: time.Unix(1, 1)},
				"file2": {Size: 200, Time: time.Unix(1, 1)},
			},
			updated: []string{"file1", "file2"},
			deleted: []string{},
		},
		{
			name: "no files match, exclude file1",
			local: map[string]fileProperties{
				"file1": {Size: 100, Time: time.Unix(0, 0)},
				"file2": {Size: 200, Time: time.Unix(0, 0)},
			},
			remote: map[string]fileProperties{
				"file1": {Size: 100, Time: time.Unix(1, 1)},
				"file2": {Size: 200, Time: time.Unix(1, 1)},
			},
			exclude: []string{"file1"},
			updated: []string{"file2"},
			deleted: []string{},
		},
		{
			name: "some local files deleted",
			local: map[string]fileProperties{
				"file1": {Size: 100, Time: time.Unix(0, 0)},
				"file2": {Size: 200, Time: time.Unix(0, 0)},
			},
			remote: map[string]fileProperties{
				"file1": {Size: 100, Time: time.Unix(0, 0)},
				"file2": {Size: 200, Time: time.Unix(0, 0)},
				"file3": {Size: 300, Time: time.Unix(0, 0)},
			},
			updated: []string{},
			deleted: []string{"file3"},
		},
		{
			name: "some match, some excluded, some deleted",
			local: map[string]fileProperties{
				"d1/file1": {Size: 100, Time: time.Unix(0, 0)},
				"d1/file2": {Size: 200, Time: time.Unix(0, 0)},
				"d3/file2": {Size: 300, Time: time.Unix(0, 0)},
			},
			remote: map[string]fileProperties{
				"d1/file1": {Size: 100, Time: time.Unix(0, 0)},
				"d4/file2": {Size: 200, Time: time.Unix(0, 0)},
			},
			exclude: []string{"d1/*"},
			updated: []string{"d3/file2"},
			deleted: []string{"d4/file2"},
		},
	}

	for _, tc := range tbl {
		t.Run(tc.name, func(t *testing.T) {
			ex := &Remote{}
			updated, deleted := ex.findUnmatchedFiles(tc.local, tc.remote, tc.exclude)
			assert.Equal(t, tc.updated, updated)
			assert.Equal(t, tc.deleted, deleted)
		})
	}
}

func Test_getRemoteFilesProperties(t *testing.T) {
	ctx := context.Background()
	hostAndPort, teardown := startTestContainer(t)
	defer teardown()

	c, err := NewConnector("testdata/test_ssh_key", time.Second*10, MakeLogs(true, false, nil))
	require.NoError(t, err)

	sess, err := c.Connect(ctx, hostAndPort, "h1", "test")
	require.NoError(t, err)
	defer sess.Close()

	// create some test data on the remote host.
	_, err = sess.Run(ctx, "mkdir -p /tmp/testdata/dir1 /tmp/testdata/dir2 && echo 'Hello' > /tmp/testdata/dir1/file1.txt && echo 'World' > /tmp/testdata/dir2/file2.txt", nil)
	require.NoError(t, err)

	props, err := sess.getRemoteFilesProperties(ctx, "/tmp/testdata", nil)
	require.NoError(t, err)

	// check if the file properties match what's expected.
	expected := map[string]fileProperties{
		"dir1/file1.txt": {
			Size:     6,
			FileName: "/tmp/testdata/dir1/file1.txt",
			IsDir:    false,
		},
		"dir2/file2.txt": {
			Size:     6,
			FileName: "/tmp/testdata/dir2/file2.txt",
			IsDir:    false,
		},
	}

	for path, prop := range props {
		t.Logf("path: %s, properties: %+v", path, prop)

		expectedProp, ok := expected[path]
		if !ok {
			t.Errorf("unexpected file: %s", path)
			continue
		}

		if prop.Size != expectedProp.Size || prop.FileName != expectedProp.FileName || prop.IsDir != expectedProp.IsDir {
			t.Errorf("properties of %s do not match. expected %+v, got %+v", path, expectedProp, prop)
		}
	}
}

func startTestContainer(t *testing.T) (hostAndPort string, teardown func()) {
	t.Helper()
	ctx := context.Background()
	pubKey, err := os.ReadFile("testdata/test_ssh_key.pub")
	require.NoError(t, err)

	req := testcontainers.ContainerRequest{
		AlwaysPullImage: true,
		Image:           "lscr.io/linuxserver/openssh-server:latest",
		ExposedPorts:    []string{"2222/tcp"},
		WaitingFor:      wait.ForAll(wait.NewLogStrategy("done."), wait.ForMappedPort("2222/tcp")).WithDeadline(time.Second * 60),
		Env: map[string]string{
			"PUBLIC_KEY": string(pubKey),
			"USER_NAME":  "test",
			"TZ":         "Etc/UTC",
		},
	}
	container, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: req,
		Started:          true,
	})
	if err != nil {
		t.Fatalf("failed to start container: %v", err)
	}

	host, err := container.Host(ctx)
	require.NoError(t, err)
	port, err := container.MappedPort(ctx, "2222")
	require.NoError(t, err)
	return fmt.Sprintf("%s:%s", host, port.Port()), func() { container.Terminate(ctx) }
}
