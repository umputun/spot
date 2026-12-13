package executor

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/pem"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"
)

func TestConnector_String(t *testing.T) {
	tests := []struct {
		name       string
		key        string
		wantSubstr string
	}{
		{"agent-only empty key", "", "private key .., "},
		{"short key", "abc", "private key abc.., "},
		{"exactly eight", "12345678", "private key 12345678.., "},
		{"long key path", "/home/user/.ssh/id_rsa", "private key /home/us.., "},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := &Connector{privateKey: tc.key, timeout: time.Second}
			var got string
			assert.NotPanics(t, func() { got = c.String() }, "String must not panic on short or empty keys")
			assert.Contains(t, got, tc.wantSubstr, "String must show at most the first 8 key chars")
		})
	}
}

func TestConnector_Connect(t *testing.T) {
	ctx := context.Background()
	hostAndPort, teardown := startTestContainer(t)
	defer teardown()

	t.Run("good connection", func(t *testing.T) {
		c, err := NewConnector("testdata/test_ssh_key", time.Second*10, MakeLogs(true, false, nil))
		require.NoError(t, err)
		sess, err := c.Connect(ctx, hostAndPort, "h1", "test")
		require.NoError(t, err)
		defer sess.Close()
	})

	t.Run("bad user", func(t *testing.T) {
		c, err := NewConnector("testdata/test_ssh_key", time.Second*10, MakeLogs(true, false, nil))
		require.NoError(t, err)
		_, err = c.Connect(ctx, hostAndPort, "h1", "test33")
		require.ErrorContains(t, err, "ssh: unable to authenticate")
	})

	t.Run("bad key", func(t *testing.T) {
		_, err := NewConnector("testdata/test_ssh_key33", time.Second*10, MakeLogs(true, false, nil))
		require.ErrorContains(t, err, "private key file \"testdata/test_ssh_key33\" does not exist", "test")
	})

	t.Run("wrong port", func(t *testing.T) {
		c, err := NewConnector("testdata/test_ssh_key", time.Second*10, MakeLogs(true, false, nil))
		require.NoError(t, err)
		_, err = c.Connect(ctx, "127.0.0.1:12345", "h1", "test")
		require.ErrorContains(t, err, "failed to dial: dial tcp 127.0.0.1:12345")
	})

	t.Run("timeout", func(t *testing.T) {
		c, err := NewConnector("testdata/test_ssh_key", time.Nanosecond, MakeLogs(true, false, nil))
		require.NoError(t, err)
		_, err = c.Connect(ctx, hostAndPort, "h1", "test")
		require.ErrorContains(t, err, "i/o timeout")
	})

	t.Run("unreachable host", func(t *testing.T) {
		c, err := NewConnector("testdata/test_ssh_key", time.Second, MakeLogs(true, false, nil))
		require.NoError(t, err)
		_, err = c.Connect(ctx, "10.255.255.1:22", "h1", "test")
		require.ErrorContains(t, err, "failed to dial: dial tcp 10.255.255.1:22")
	})
}

func TestConnector_WithAgent(t *testing.T) {
	inAgent, notInAgent := genEd25519(t), genEd25519(t)
	startTestAgent(t, genEd25519(t), inAgent)
	dir := t.TempDir()

	var logBuf bytes.Buffer
	log.SetOutput(&logBuf)
	defer log.SetOutput(os.Stderr)

	t.Run("key in agent", func(t *testing.T) {
		logBuf.Reset()
		c := &Connector{privateKey: writeKey(t, dir, "in", inAgent, "", false)}
		c.WithAgent()
		require.NotNil(t, c.preferredKey)
		assert.Equal(t, pubOf(t, inAgent).Marshal(), c.preferredKey.Marshal())
		assert.NotContains(t, logBuf.String(), "[WARN]")
	})

	t.Run("key not in agent warns once and keeps agent order", func(t *testing.T) {
		logBuf.Reset()
		c := &Connector{privateKey: writeKey(t, dir, "out", notInAgent, "", false)}
		c.WithAgent()
		assert.Nil(t, c.preferredKey)
		assert.Equal(t, 1, bytes.Count(logBuf.Bytes(), []byte("is not in the ssh agent")))
	})

	t.Run("stalled agent", func(t *testing.T) {
		sock, err := net.Listen("unix", filepath.Join(dir, "s.sock")) // parent dir keeps the path short for macOS
		require.NoError(t, err)
		defer sock.Close()
		stop := make(chan struct{})
		defer close(stop)
		go func() { // accept and never reply
			for {
				conn, err := sock.Accept()
				if err != nil {
					return
				}
				go func() { <-stop; conn.Close() }()
			}
		}()
		t.Setenv("SSH_AUTH_SOCK", sock.Addr().String())

		logBuf.Reset()
		c := &Connector{privateKey: writeKey(t, dir, "stalled", inAgent, "", false), timeout: 100 * time.Millisecond}
		done := make(chan struct{})
		go func() {
			c.WithAgent()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("WithAgent blocked on a stalled agent")
		}
		assert.Contains(t, logBuf.String(), "[WARN] can't list ssh agent keys")
		assert.Contains(t, logBuf.String(), "i/o timeout")
		require.NotNil(t, c.preferredKey, "public key is still used when the agent can't be listed")
		assert.Equal(t, pubOf(t, inAgent).Marshal(), c.preferredKey.Marshal())
	})

	t.Run("no key, agent only", func(t *testing.T) {
		c := &Connector{}
		c.WithAgent()
		assert.Nil(t, c.preferredKey)
		assert.True(t, c.enableAgent)
	})
}

func TestConnector_StalledAgent(t *testing.T) {
	addr := startTestSSHServer(t, hostSigner(t, "ed25519"))
	sock, err := net.Listen("unix", filepath.Join(t.TempDir(), "s.sock"))
	require.NoError(t, err)
	defer sock.Close()
	t.Setenv("SSH_AUTH_SOCK", sock.Addr().String())

	c, err := NewConnector("", 200*time.Millisecond, MakeLogs(false, false, nil))
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() {
		_, err := c.Connect(t.Context(), addr, "h1", "test")
		done <- err
	}()
	select {
	case err := <-done:
		require.ErrorContains(t, err, "i/o timeout")
	case <-time.After(5 * time.Second):
		t.Fatal("connect blocked on a stalled agent")
	}
}

func TestConnector_SlowSign(t *testing.T) {
	addr := startTestSSHServer(t, hostSigner(t, "ed25519"))
	keyring := agent.NewKeyring()
	require.NoError(t, keyring.Add(agent.AddedKey{PrivateKey: genEd25519(t)}))
	serveTestAgent(t, slowSignAgent{Agent: keyring, delay: 500 * time.Millisecond})

	c, err := NewConnector("", 200*time.Millisecond, MakeLogs(false, false, nil))
	require.NoError(t, err)
	sess, err := c.Connect(t.Context(), addr, "h1", "test")
	require.NoError(t, err, "the timeout bounds listing the keys, not signing")
	require.NoError(t, sess.Close())
}

func TestConnector_publicKey(t *testing.T) {
	dir := t.TempDir()
	key := genEd25519(t)
	want := pubOf(t, key).Marshal()

	t.Run("from .pub", func(t *testing.T) {
		path := writeKey(t, dir, "withpub", key, "", true)
		require.NoError(t, os.WriteFile(path, []byte("not a key the parser can read"), 0o600)) // like an sk key
		pub, err := (&Connector{privateKey: path}).publicKey()
		require.NoError(t, err)
		assert.Equal(t, want, pub.Marshal())
	})

	t.Run("from unencrypted private key", func(t *testing.T) {
		pub, err := (&Connector{privateKey: writeKey(t, dir, "plain", key, "", false)}).publicKey()
		require.NoError(t, err)
		assert.Equal(t, want, pub.Marshal())
	})

	t.Run("from passphrase-protected private key", func(t *testing.T) {
		pub, err := (&Connector{privateKey: writeKey(t, dir, "enc", key, "secret", false)}).publicKey()
		require.NoError(t, err)
		assert.Equal(t, want, pub.Marshal())
	})

	t.Run("unparsable key without .pub", func(t *testing.T) {
		path := filepath.Join(dir, "sk_no_pub")
		require.NoError(t, os.WriteFile(path, []byte("not a key the parser can read"), 0o600))
		_, err := (&Connector{privateKey: path}).publicKey()
		require.ErrorContains(t, err, "no "+path+".pub (needed for PEM-encrypted and sk keys)")
	})

	t.Run("bad .pub", func(t *testing.T) {
		path := filepath.Join(dir, "badpub")
		require.NoError(t, os.WriteFile(path+".pub", []byte("garbage"), 0o600))
		_, err := (&Connector{privateKey: path}).publicKey()
		require.ErrorContains(t, err, "can't parse "+path+".pub")
	})
}

func TestConnector_preferKey(t *testing.T) {
	signers := make([]ssh.Signer, 0, 4)
	for range 4 {
		s, err := ssh.NewSignerFromKey(genEd25519(t))
		require.NoError(t, err)
		signers = append(signers, s)
	}
	other, err := ssh.NewSignerFromKey(genEd25519(t))
	require.NoError(t, err)

	tests := []struct {
		name string
		key  ssh.PublicKey
		want []ssh.Signer
	}{
		{"nil key keeps order", nil, signers},
		{"first stays first", signers[0].PublicKey(), signers},
		{"middle moves to front", signers[2].PublicKey(), []ssh.Signer{signers[2], signers[0], signers[1], signers[3]}},
		{"last moves to front", signers[3].PublicKey(), []ssh.Signer{signers[3], signers[0], signers[1], signers[2]}},
		{"no match keeps order", other.PublicKey(), signers},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := append([]ssh.Signer(nil), signers...)
			assert.Equal(t, tc.want, (&Connector{preferredKey: tc.key}).preferKey(in))
			assert.Equal(t, signers, in, "input must not be modified")
		})
	}
}

func TestConnector_WithKnownHosts(t *testing.T) {
	edKey, ecKey, rsaKey, otherKey := hostSigner(t, "ed25519"), hostSigner(t, "ecdsa"), hostSigner(t, "rsa"), hostSigner(t, "ed25519")
	addr := startTestSSHServer(t, edKey, ecKey, rsaKey)
	edOnly := startTestSSHServer(t, edKey)
	line := func(host string, key ssh.Signer) string { return knownhosts.Line([]string{host}, key.PublicKey()) }
	hashed := knownhosts.HashHostname(knownhosts.Normalize(addr)) + " " + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(edKey.PublicKey())))
	bare, _, err := net.SplitHostPort(addr)
	require.NoError(t, err)

	tests := []struct {
		name, addr string
		lines      []string
		err        string
	}{
		{"known host, all keys recorded", addr, []string{line(addr, edKey), line(addr, ecKey), line(addr, rsaKey)}, ""},
		{"only ed25519 recorded", addr, []string{line(addr, edKey)}, ""},
		{"only ecdsa recorded", addr, []string{line(addr, ecKey)}, ""},
		{"only rsa recorded", addr, []string{line(addr, rsaKey)}, ""},
		{"hashed entry", addr, []string{hashed}, ""},
		{"malformed line next to a valid one", addr, []string{"garbage", line(addr, edKey)}, ""},
		{"unknown host", addr, []string{line("example.com", edKey)}, "knownhosts: key is unknown"},
		{"changed key of the same type", edOnly, []string{line(edOnly, otherKey)}, "knownhosts: key mismatch"},
		{"recorded key type not served", edOnly, []string{line(edOnly, rsaKey)}, "no common algorithm for host key"},
		{"entry without the non-standard port", addr, []string{line(bare, edKey)}, "knownhosts: key is unknown"},
		{"cert authority entry", edOnly, []string{"@cert-authority " + line(edOnly, otherKey)}, "knownhosts: key mismatch"},
		{"revoked key", edOnly, []string{line(edOnly, edKey), "@revoked " + line("*", edKey)}, "knownhosts: key is revoked"},
		{"empty file", addr, nil, "knownhosts: key is unknown"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c, err := NewConnector(writeKey(t, t.TempDir(), "key", genEd25519(t), "", false), 10*time.Second, MakeLogs(true, false, nil))
			require.NoError(t, err)
			c, err = c.WithKnownHosts(writeKnownHosts(t, tc.lines...))
			require.NoError(t, err)

			sess, err := c.Connect(t.Context(), tc.addr, "h1", "test")
			if tc.err != "" {
				require.ErrorContains(t, err, tc.err)
				return
			}
			require.NoError(t, err)
			require.NoError(t, sess.Close())
		})
	}

	t.Run("option not set accepts any key", func(t *testing.T) {
		c, err := NewConnector(writeKey(t, t.TempDir(), "key", genEd25519(t), "", false), 10*time.Second, MakeLogs(true, false, nil))
		require.NoError(t, err)
		sess, err := c.Connect(t.Context(), addr, "h1", "test")
		require.NoError(t, err)
		require.NoError(t, sess.Close())
	})

	t.Run("missing file", func(t *testing.T) {
		_, err := (&Connector{}).WithKnownHosts(filepath.Join(t.TempDir(), "missing"))
		require.ErrorIs(t, err, os.ErrNotExist)
		require.ErrorContains(t, err, "can't load known hosts")
	})

	t.Run("malformed lines only", func(t *testing.T) {
		_, err := (&Connector{}).WithKnownHosts(writeKnownHosts(t, "garbage", "more garbage"))
		require.ErrorContains(t, err, "no valid entries")
	})
}

func TestConnector_hostKeyAlgorithms(t *testing.T) {
	const host = "example.com:22"
	edKey, edKey2, rsaKey := hostSigner(t, "ed25519"), hostSigner(t, "ed25519"), hostSigner(t, "rsa")
	file := writeKnownHosts(t, knownhosts.Line([]string{host}, rsaKey.PublicKey()),
		knownhosts.Line([]string{host}, edKey.PublicKey()), knownhosts.Line([]string{host}, edKey2.PublicKey()))
	c, err := (&Connector{}).WithKnownHosts(file)
	require.NoError(t, err)
	remote := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 22}

	assert.Equal(t, []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoED25519}, c.hostKeyAlgorithms(host, remote))
	assert.Empty(t, c.hostKeyAlgorithms("other.com:22", remote))
}

func startTestSSHServer(t *testing.T, hostKeys ...ssh.Signer) (addr string) {
	t.Helper()
	return serveTestSSH(t, hostKeys, func(ch ssh.NewChannel) { _ = ch.Reject(ssh.Prohibited, "no channels") })
}

func serveTestSSH(t *testing.T, hostKeys []ssh.Signer, onChannel func(ssh.NewChannel)) (addr string) {
	t.Helper()
	conf := &ssh.ServerConfig{
		PublicKeyCallback: func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) { return &ssh.Permissions{}, nil },
	}
	for _, k := range hostKeys {
		conf.AddHostKey(k)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				sc, chans, reqs, err := ssh.NewServerConn(conn, conf)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(reqs)
				go func() {
					for ch := range chans {
						go onChannel(ch)
					}
				}()
				_ = sc.Wait()
			}()
		}
	}()
	return ln.Addr().String()
}

func hostSigner(t *testing.T, kind string) ssh.Signer {
	t.Helper()
	var key crypto.Signer
	var err error
	switch kind {
	case "ecdsa":
		key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	case "rsa":
		key, err = rsa.GenerateKey(rand.Reader, 2048)
	default:
		key = genEd25519(t)
	}
	require.NoError(t, err)
	signer, err := ssh.NewSignerFromSigner(key)
	require.NoError(t, err)
	return signer
}

func writeKnownHosts(t *testing.T, lines ...string) (file string) {
	t.Helper()
	file = filepath.Join(t.TempDir(), "known_hosts")
	require.NoError(t, os.WriteFile(file, []byte(strings.Join(lines, "\n")), 0o600))
	return file
}

// startTestAgent serves an in-memory agent holding keys, in the given order, and points SSH_AUTH_SOCK at it.
func startTestAgent(t *testing.T, keys ...ed25519.PrivateKey) {
	t.Helper()
	keyring := agent.NewKeyring()
	for _, k := range keys {
		require.NoError(t, keyring.Add(agent.AddedKey{PrivateKey: k}))
	}
	serveTestAgent(t, keyring)
}

type slowSignAgent struct {
	agent.Agent
	delay time.Duration
}

func (a slowSignAgent) Sign(key ssh.PublicKey, data []byte) (*ssh.Signature, error) {
	time.Sleep(a.delay)
	return a.Agent.Sign(key, data)
}

func serveTestAgent(t *testing.T, keyring agent.Agent) {
	t.Helper()
	sock, err := net.Listen("unix", filepath.Join(t.TempDir(), "agent.sock"))
	require.NoError(t, err)
	t.Cleanup(func() { sock.Close() })

	go func() {
		for {
			c, err := sock.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_ = agent.ServeAgent(keyring, c)
			}()
		}
	}()
	t.Setenv("SSH_AUTH_SOCK", sock.Addr().String())
}

func genEd25519(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	return priv
}

func pubOf(t *testing.T, key ed25519.PrivateKey) ssh.PublicKey {
	t.Helper()
	pub, err := ssh.NewPublicKey(key.Public())
	require.NoError(t, err)
	return pub
}

// writeKey writes key as an OpenSSH private key file, encrypted if passphrase is set, and
// optionally the matching .pub. Returns the private key path.
func writeKey(t *testing.T, dir, name string, key ed25519.PrivateKey, passphrase string, withPub bool) string {
	t.Helper()
	var block *pem.Block
	var err error
	if passphrase != "" {
		block, err = ssh.MarshalPrivateKeyWithPassphrase(key, "", []byte(passphrase))
	} else {
		block, err = ssh.MarshalPrivateKey(key, "")
	}
	require.NoError(t, err)
	path := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(path, pem.EncodeToMemory(block), 0o600))
	if withPub {
		require.NoError(t, os.WriteFile(path+".pub", ssh.MarshalAuthorizedKey(pubOf(t, key)), 0o600))
	}
	return path
}
