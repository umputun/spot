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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-pkgz/fileutils"
	"github.com/pkg/sftp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/umputun/spot/internal/testport"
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

func TestExecuter_UploadOneGlobMatchIntoDir(t *testing.T) {
	ctx := context.Background()
	hostAndPort, teardown := startTestContainer(t)
	defer teardown()

	c, err := NewConnector("testdata/test_ssh_key", time.Second*10, MakeLogs(true, false, nil))
	require.NoError(t, err)
	sess, err := c.Connect(ctx, hostAndPort, "h1", "test")
	require.NoError(t, err)
	defer sess.Close()

	t.Run("existing directory", func(t *testing.T) {
		err := sess.Upload(ctx, "testdata/data2.txt", "/tmp/one/data2.txt", &UpDownOpts{Mkdir: true})
		require.NoError(t, err)
		err = sess.Upload(ctx, "testdata/data1*.txt", "/tmp/one", &UpDownOpts{IntoDir: true})
		require.NoError(t, err)
		assertRemoteFile(ctx, t, sess, "/tmp/one/data1.txt", "testdata/data1.txt")
	})

	t.Run("chmod+x on an existing identical file", func(t *testing.T) {
		err := sess.Upload(ctx, "testdata/data1.txt", "/tmp/x/data1.txt", &UpDownOpts{Mkdir: true})
		require.NoError(t, err)
		err = sess.Upload(ctx, "testdata/data1*.txt", "/tmp/x", &UpDownOpts{IntoDir: true, ChmodX: true})
		require.NoError(t, err)
		out, err := sess.Run(ctx, "stat -c '%A' /tmp/x/data1.txt", nil)
		require.NoError(t, err)
		require.Len(t, out, 1)
		assert.Regexp(t, "^-rwx", out[0])
	})

	t.Run("trailing slash", func(t *testing.T) {
		err := sess.Upload(ctx, "testdata/data1*.txt", "/tmp/new/", &UpDownOpts{Mkdir: true})
		require.NoError(t, err)
		assertRemoteFile(ctx, t, sess, "/tmp/new/data1.txt", "testdata/data1.txt")
	})

	t.Run("several matches do not go into a directory named like one of them", func(t *testing.T) {
		_, err := sess.Run(ctx, "mkdir -p /tmp/multi/data1.txt", nil)
		require.NoError(t, err)
		err = sess.Upload(ctx, "testdata/data*.txt", "/tmp/multi", &UpDownOpts{IntoDir: true})
		require.Error(t, err)
		out, err := sess.Run(ctx, "ls -A /tmp/multi/data1.txt", nil)
		require.NoError(t, err)
		assert.Empty(t, out)
	})

	t.Run("mkdir keeps dot-dot after a symlink", func(t *testing.T) {
		_, err := sess.Run(ctx, "mkdir -p /tmp/rel/v1 && ln -sfn /tmp/rel/v1 /tmp/cur", nil)
		require.NoError(t, err)
		err = sess.Upload(ctx, "testdata/data*.txt", "/tmp/cur/../bin", &UpDownOpts{Mkdir: true})
		require.NoError(t, err)
		assertRemoteFile(ctx, t, sess, "/tmp/rel/bin/data1.txt", "testdata/data1.txt")
		out, err := sess.Run(ctx, "test -e /tmp/bin && echo exists || echo absent", nil)
		require.NoError(t, err)
		assert.Equal(t, []string{"absent"}, out)
	})

	t.Run("sync does not write a file into a directory of the same name", func(t *testing.T) {
		src := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(src, "x"), []byte("file"), 0o644))
		_, err := sess.Run(ctx, "mkdir -p /tmp/collide/x", nil)
		require.NoError(t, err)
		_, err = sess.Sync(ctx, src, "/tmp/collide", &SyncOpts{})
		require.Error(t, err)
		out, err := sess.Run(ctx, "ls -A /tmp/collide/x", nil)
		require.NoError(t, err)
		assert.Empty(t, out)
	})
}

func assertRemoteFile(ctx context.Context, t *testing.T, sess *Remote, remote, local string) {
	t.Helper()
	tmpFile := filepath.Join(t.TempDir(), filepath.Base(remote))
	require.NoError(t, sess.Download(ctx, remote, tmpFile, nil))
	exp, err := os.ReadFile(local)
	require.NoError(t, err)
	act, err := os.ReadFile(tmpFile)
	require.NoError(t, err)
	assert.Equal(t, string(exp), string(act))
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

func TestExecuter_UploadDirectorySource(t *testing.T) {
	ctx := context.Background()
	hostAndPort, teardown := startTestContainer(t)
	defer teardown()

	c, err := NewConnector("testdata/test_ssh_key", time.Second*10, MakeLogs(true, false, nil))
	require.NoError(t, err)
	sess, err := c.Connect(ctx, hostAndPort, "h1", "test")
	require.NoError(t, err)
	defer sess.Close()

	src := filepath.Join(t.TempDir(), "defaults")
	require.NoError(t, os.Mkdir(src, 0o755))
	_, err = sess.Run(ctx, "mkdir -p /tmp/dirsrc && echo 'keep me' > /tmp/dirsrc/defaults", nil)
	require.NoError(t, err)

	t.Run("existing remote file is kept", func(t *testing.T) {
		err := sess.Upload(ctx, src, "/tmp/dirsrc/defaults", &UpDownOpts{Force: true})
		require.ErrorContains(t, err, "is a directory")
		out, err := sess.Run(ctx, "cat /tmp/dirsrc/defaults", nil)
		require.NoError(t, err)
		assert.Equal(t, []string{"keep me"}, out)
	})

	t.Run("no remote file is created", func(t *testing.T) {
		err := sess.Upload(ctx, src, "/tmp/dirsrc/other", &UpDownOpts{Force: true})
		require.ErrorContains(t, err, "is a directory")
		out, err := sess.Run(ctx, "ls -1 /tmp/dirsrc", nil)
		require.NoError(t, err)
		assert.Equal(t, []string{"defaults"}, out)
	})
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

func TestExecuter_UploadCanceledKeepsRemoteFile(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hostAndPort, teardown := startTestContainer(t)
	defer teardown()

	c, err := NewConnector("testdata/test_ssh_key", time.Second*10, MakeLogs(true, false, nil))
	require.NoError(t, err)
	sess, err := c.Connect(ctx, hostAndPort, "h1", "test")
	require.NoError(t, err)
	defer sess.Close()

	_, err = sess.Run(ctx, "mkdir -p /tmp/cancel && echo 'keep me' > /tmp/cancel/data1.txt", nil)
	require.NoError(t, err)
	cancel()

	tbl := []struct {
		name   string
		upload func() error
	}{
		{name: "upload", upload: func() error {
			return sess.Upload(ctx, "testdata/data1.txt", "/tmp/cancel/data1.txt", &UpDownOpts{Force: true})
		}},
		{name: "sftp upload", upload: func() error {
			return sess.sftpUpload(ctx, sftpReq{client: sess.client, localFile: "testdata/data1.txt",
				remoteFile: "/tmp/cancel/data1.txt", force: true})
		}},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			require.ErrorContains(t, tt.upload(), "context canceled")
			out, err := sess.Run(context.Background(), "cat /tmp/cancel/data1.txt", nil)
			require.NoError(t, err)
			assert.Equal(t, []string{"keep me"}, out)
		})
	}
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

func TestRemote_WritePrivateFile(t *testing.T) {
	ctx := context.Background()
	hostAndPort, teardown := startTestContainer(t)
	defer teardown()

	c, err := NewConnector("testdata/test_ssh_key", time.Second*10, MakeLogs(true, false, nil))
	require.NoError(t, err)
	sess, err := c.Connect(ctx, hostAndPort, "h1", "test")
	require.NoError(t, err)
	defer sess.Close()

	run := func(t *testing.T, cmd string) string {
		t.Helper()
		out, e := sess.Run(ctx, cmd, nil)
		require.NoError(t, e)
		return strings.Join(out, "\n")
	}
	run(t, "mkdir -p /tmp/priv/ro /tmp/priv/target && chmod 555 /tmp/priv/ro")

	t.Run("new file", func(t *testing.T) {
		require.NoError(t, sess.WritePrivateFile(ctx, "/tmp/priv/new.env", []byte("A=\"1\"\nB=\"2\"\n")))
		assert.Equal(t, "A=\"1\"\nB=\"2\"", run(t, "cat /tmp/priv/new.env"))
		assert.Equal(t, "600 test", run(t, "stat -c '%a %U' /tmp/priv/new.env"))
	})

	t.Run("replaced file", func(t *testing.T) {
		run(t, "echo longer old content > /tmp/priv/old.env && chmod 644 /tmp/priv/old.env")
		require.NoError(t, sess.WritePrivateFile(ctx, "/tmp/priv/old.env", []byte("new\n")))
		assert.Equal(t, "new", run(t, "cat /tmp/priv/old.env"))
		assert.Equal(t, "600", run(t, "stat -c '%a' /tmp/priv/old.env"))
	})

	t.Run("large content", func(t *testing.T) {
		require.NoError(t, sess.WritePrivateFile(ctx, "/tmp/priv/large.env", bytes.Repeat([]byte("x"), 1<<20)))
		assert.Equal(t, "1048576 600", run(t, "stat -c '%s %a' /tmp/priv/large.env"))
	})

	t.Run("missing directory", func(t *testing.T) {
		err := sess.WritePrivateFile(ctx, "/tmp/priv/missing/f.env", []byte("content-marker"))
		require.ErrorIs(t, err, os.ErrNotExist)
		require.ErrorContains(t, err, `failed to write file "/tmp/priv/missing/f.env": can't create staging directory`)
		assert.NotContains(t, err.Error(), "content-marker")
	})

	t.Run("directory not writable", func(t *testing.T) {
		err := sess.WritePrivateFile(ctx, "/tmp/priv/ro/f.env", []byte("content"))
		require.ErrorIs(t, err, os.ErrPermission)
	})

	t.Run("target is a directory", func(t *testing.T) {
		err := sess.WritePrivateFile(ctx, "/tmp/priv/target", []byte("content"))
		require.ErrorContains(t, err, "can't rename staged file")
		assert.Equal(t, "directory", run(t, "stat -c '%F' /tmp/priv/target"))
	})

	t.Run("canceled before the write", func(t *testing.T) {
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		run(t, "echo old > /tmp/priv/canceled.env")
		require.ErrorIs(t, sess.WritePrivateFile(canceled, "/tmp/priv/canceled.env", []byte("new")), context.Canceled)
		assert.Equal(t, "old", run(t, "cat /tmp/priv/canceled.env"))
	})

	t.Run("not connected", func(t *testing.T) {
		require.EqualError(t, (&Remote{}).WritePrivateFile(ctx, "/tmp/f.env", nil), "client is not connected")
	})

	assert.Empty(t, run(t, "find /tmp/priv -name '.spot-*'"), "no staging left")
}

func TestRemote_WritePrivateFileStaging(t *testing.T) {
	const oldContent = "old content"
	setup := func(t *testing.T) (sess *Remote, dir *testSFTPDir, target string) {
		t.Helper()
		dir = &testSFTPDir{root: t.TempDir()}
		target = filepath.Join(dir.root, "app.env")
		require.NoError(t, os.WriteFile(target, []byte(oldContent), 0o644))
		sess = dir.connect(t)
		return sess, dir, target
	}
	assertFiles := func(t *testing.T, root, want string) {
		t.Helper()
		entries, err := os.ReadDir(root)
		require.NoError(t, err)
		require.Len(t, entries, 1, "no staging left")
		got, err := os.ReadFile(filepath.Join(root, "app.env"))
		require.NoError(t, err)
		assert.Equal(t, want, string(got))
	}

	t.Run("private before the first write", func(t *testing.T) {
		sess, dir, target := setup(t)
		dir.onWrite = func(staged string) {
			assert.Equal(t, dir.root, filepath.Dir(filepath.Dir(staged)))
			fi, err := os.Stat(staged)
			if assert.NoError(t, err) {
				assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
			}
			fi, err = os.Stat(filepath.Dir(staged))
			if assert.NoError(t, err) {
				assert.Equal(t, os.FileMode(0o700), fi.Mode().Perm())
			}
		}
		require.NoError(t, sess.WritePrivateFile(t.Context(), target, []byte("new content")))
		assertFiles(t, dir.root, "new content")
		assert.Equal(t, []string{"Mkdir", "Setstat", "Put", "Setstat", "PosixRename", "Rmdir"}, dir.calls())
	})

	t.Run("failed rename", func(t *testing.T) {
		sess, dir, target := setup(t)
		dir.renameErr = sftp.ErrSSHFxPermissionDenied
		require.ErrorContains(t, sess.WritePrivateFile(t.Context(), target, []byte("new content")), "can't rename staged file")
		assertFiles(t, dir.root, oldContent)
		assert.Equal(t, []string{"Mkdir", "Setstat", "Put", "Setstat", "PosixRename", "Remove", "Rmdir"}, dir.calls())
		assert.NotContains(t, dir.removedFiles(), target)
	})

	t.Run("failed write", func(t *testing.T) {
		sess, dir, target := setup(t)
		dir.writeErr = sftp.ErrSSHFxFailure
		require.ErrorContains(t, sess.WritePrivateFile(t.Context(), target, []byte("new content")), "can't write staged file")
		assertFiles(t, dir.root, oldContent)
		assert.NotContains(t, dir.calls(), "PosixRename")
	})

	t.Run("canceled during the write", func(t *testing.T) {
		sess, dir, target := setup(t)
		ctx, cancel := context.WithCancel(t.Context())
		dir.onWrite = func(string) { cancel() }
		require.ErrorIs(t, sess.WritePrivateFile(ctx, target, []byte("new content")), context.Canceled)
		assertFiles(t, dir.root, oldContent)
		assert.NotContains(t, dir.calls(), "PosixRename")
	})

	t.Run("canceled before the rename", func(t *testing.T) {
		sess, dir, target := setup(t)
		ctx, cancel := context.WithCancel(t.Context())
		dir.onClose = cancel
		require.ErrorIs(t, sess.WritePrivateFile(ctx, target, []byte("new content")), context.Canceled)
		assertFiles(t, dir.root, oldContent)
		assert.NotContains(t, dir.calls(), "PosixRename")
	})

	t.Run("canceled after the rename", func(t *testing.T) {
		sess, dir, target := setup(t)
		ctx, cancel := context.WithCancel(t.Context())
		dir.onRenamed = cancel
		require.NoError(t, sess.WritePrivateFile(ctx, target, []byte("new content")))
		require.ErrorIs(t, ctx.Err(), context.Canceled)
		assertFiles(t, dir.root, "new content")
	})

	t.Run("stuck server returns after the grace", func(t *testing.T) {
		sess, dir, target := setup(t)
		ctx, cancel := context.WithCancel(t.Context())
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		dir.onWrite = func(string) { cancel(); <-release }

		done := make(chan error, 1)
		st := time.Now()
		go func() { done <- sess.WritePrivateFile(ctx, target, []byte("new content")) }()
		select {
		case err := <-done:
			require.ErrorIs(t, err, context.Canceled)
			assert.GreaterOrEqual(t, time.Since(st), sftpCancelGrace)
		case <-time.After(sftpCancelGrace + 10*time.Second):
			t.Fatal("write did not return after the cancel grace")
		}
		got, err := os.ReadFile(target)
		require.NoError(t, err)
		assert.Equal(t, oldContent, string(got))
	})
}

func TestRemote_UploadModeDuringCopy(t *testing.T) {
	tbl := []struct {
		name         string
		existing     os.FileMode
		mode, during os.FileMode
	}{
		{name: "new private file", mode: 0o600, during: 0o600},
		{name: "new executable", mode: 0o755, during: 0o600},
		{name: "existing file keeps its mode until the end", existing: 0o640, mode: 0o755, during: 0o640},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			dir := &testSFTPDir{root: t.TempDir()}
			src, dst := filepath.Join(t.TempDir(), "src"), filepath.Join(dir.root, "dst")
			require.NoError(t, os.WriteFile(src, []byte("content"), 0o600))
			require.NoError(t, os.Chmod(src, tt.mode))
			if tt.existing != 0 {
				require.NoError(t, os.WriteFile(dst, []byte("old"), 0o600))
				require.NoError(t, os.Chmod(dst, tt.existing))
			}
			dir.onWrite = func(file string) {
				fi, err := os.Stat(file)
				if assert.NoError(t, err) {
					assert.Equal(t, tt.during, fi.Mode().Perm())
				}
			}
			require.NoError(t, dir.connect(t).Upload(t.Context(), src, dst, nil))
			content, err := os.ReadFile(dst)
			require.NoError(t, err)
			assert.Equal(t, "content", string(content))
			fi, err := os.Stat(dst)
			require.NoError(t, err)
			assert.Equal(t, tt.mode, fi.Mode().Perm())
		})
	}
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
		AlwaysPullImage:    true,
		Image:              "lscr.io/linuxserver/openssh-server:latest",
		ExposedPorts:       []string{"2222/tcp"},
		HostConfigModifier: testport.Bind(t, "2222/tcp"),
		WaitingFor:         wait.ForAll(wait.NewLogStrategy("done."), wait.ForMappedPort("2222/tcp")).WithDeadline(time.Second * 60),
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

type testSFTPDir struct {
	root      string
	onWrite   func(file string)
	onClose   func()
	onRenamed func()
	writeErr  error
	renameErr error

	mu      sync.Mutex
	methods []string
	removed []string
}

func (d *testSFTPDir) connect(t *testing.T) *Remote {
	t.Helper()
	addr := serveTestSSH(t, []ssh.Signer{hostSigner(t, "ed25519")}, func(nc ssh.NewChannel) {
		ch, reqs, err := nc.Accept()
		if err != nil {
			return
		}
		go func() {
			for req := range reqs {
				_ = req.Reply(req.Type == "subsystem", nil)
			}
		}()
		_ = sftp.NewRequestServer(ch, sftp.Handlers{FileGet: d, FilePut: d, FileCmd: d, FileList: d}).Serve()
		_ = ch.Close()
	})
	c, err := NewConnector(writeKey(t, t.TempDir(), "key", genEd25519(t), "", false), 10*time.Second, MakeLogs(true, false, nil))
	require.NoError(t, err)
	sess, err := c.Connect(t.Context(), addr, "h1", "test")
	require.NoError(t, err)
	t.Cleanup(func() { sess.Close() })
	return sess
}

func (d *testSFTPDir) record(r *sftp.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.methods = append(d.methods, r.Method)
	if r.Method == "Remove" {
		d.removed = append(d.removed, r.Filepath)
	}
}

func (d *testSFTPDir) calls() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.methods)
}

func (d *testSFTPDir) removedFiles() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.removed)
}

func (d *testSFTPDir) Fileread(*sftp.Request) (io.ReaderAt, error) {
	return nil, sftp.ErrSSHFxOpUnsupported
}

func (d *testSFTPDir) Filelist(r *sftp.Request) (sftp.ListerAt, error) {
	if r.Method != "Stat" {
		return nil, sftp.ErrSSHFxOpUnsupported
	}
	fi, err := os.Stat(r.Filepath)
	if err != nil {
		return nil, err
	}
	return testSFTPStat{fi}, nil
}

func (d *testSFTPDir) Filewrite(r *sftp.Request) (io.WriterAt, error) {
	d.record(r)
	flags := os.O_WRONLY | os.O_CREATE
	if r.Pflags().Excl {
		flags |= os.O_EXCL
	}
	fh, err := os.OpenFile(r.Filepath, flags, 0o644)
	if err != nil {
		return nil, err
	}
	return &testSFTPFile{File: fh, dir: d}, nil
}

func (d *testSFTPDir) Filecmd(r *sftp.Request) error {
	d.record(r)
	switch r.Method {
	case "Mkdir":
		return os.Mkdir(r.Filepath, 0o755)
	case "Setstat":
		if !r.AttrFlags().Permissions {
			return nil
		}
		return os.Chmod(r.Filepath, r.Attributes().FileMode())
	case "Remove", "Rmdir":
		return os.Remove(r.Filepath)
	}
	return sftp.ErrSSHFxOpUnsupported
}

func (d *testSFTPDir) PosixRename(r *sftp.Request) error {
	d.record(r)
	if d.renameErr != nil {
		return d.renameErr
	}
	if err := os.Rename(r.Filepath, r.Target); err != nil {
		return err
	}
	if d.onRenamed != nil {
		d.onRenamed()
	}
	return nil
}

type testSFTPStat struct{ os.FileInfo }

func (s testSFTPStat) ListAt(list []os.FileInfo, off int64) (int, error) {
	if off > 0 {
		return 0, io.EOF
	}
	return copy(list, []os.FileInfo{s.FileInfo}), io.EOF
}

type testSFTPFile struct {
	*os.File
	dir *testSFTPDir
}

func (f *testSFTPFile) WriteAt(p []byte, off int64) (int, error) {
	if f.dir.onWrite != nil {
		f.dir.onWrite(f.Name())
	}
	if f.dir.writeErr != nil {
		return 0, f.dir.writeErr
	}
	return f.File.WriteAt(p, off)
}

func (f *testSFTPFile) Close() error {
	if f.dir.onClose != nil {
		f.dir.onClose()
	}
	return f.File.Close()
}
