package secrets

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/umputun/spot/internal/testport"
)

func TestInternalProvider_EncryptionDecryption(t *testing.T) {

	t.Run("good key", func(t *testing.T) {
		p := &InternalProvider{key: []byte("test_key")}
		er, err := p.encrypt("test_value")
		require.NoError(t, err)
		t.Logf("encrypted value: %s", er)
		dr, err := p.decrypt(er)
		require.NoError(t, err)
		assert.Equal(t, "test_value", dr)
	})

	t.Run("bad key", func(t *testing.T) {
		p := &InternalProvider{key: []byte("test_key")}
		er, err := p.encrypt("test_value")
		require.NoError(t, err)
		t.Logf("encrypted value: %s", er)
		p.key = []byte("bad_key")
		_, err = p.decrypt(er)
		require.Error(t, err)
	})

	t.Run("short ciphertext returns error, not panic", func(t *testing.T) {
		p := &InternalProvider{key: []byte("test_key")}
		// valid base64 that decodes to fewer than 40 bytes (nonce+salt)
		short := base64.StdEncoding.EncodeToString([]byte("too short"))
		var err error
		assert.NotPanics(t, func() { _, err = p.decrypt(short) })
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid ciphertext")
	})

	t.Run("invalid base64 returns error", func(t *testing.T) {
		p := &InternalProvider{key: []byte("test_key")}
		_, err := p.decrypt("not-valid-base64!!!")
		require.Error(t, err)
	})
}

func TestNewInternalProvider_ConnectionStringNotLogged(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)

	_, err := NewInternalProvider(filepath.Join(t.TempDir(), "conn-marker.db"), []byte("key"))
	require.NoError(t, err)
	assert.Contains(t, buf.String(), "sqlite")
	assert.NotContains(t, buf.String(), "conn-marker")
}

func TestNewInternalProvider_MalformedConnectionNotPrinted(t *testing.T) {
	for _, conn := range []string{"postgres://spot:p%ss@db:5432/spot", "postgres://spot:pa/ss@db:5432/spot"} {
		_, err := NewInternalProvider(conn, []byte("key"))
		require.EqualError(t, err, "can't parse postgres connection string")
	}
}

func TestInternalProvider(t *testing.T) {
	ctx := context.Background()

	pgContainer, pgConnString, mysqlContainer, mysqlConnString := setupTestContainers(t)

	defer func() {
		require.NoError(t, pgContainer.Terminate(ctx))
		require.NoError(t, mysqlContainer.Terminate(ctx))
		require.NoError(t, os.Remove("/tmp/test_secrets.db"))
	}()

	testCases := []struct {
		name       string
		dbType     string
		connString string
		secretKey  string
		wantError  bool
	}{
		{
			name:       "SQLite",
			dbType:     "sqlite",
			connString: "file:///tmp/test_secrets.db",
			secretKey:  "test_key",
		},
		{
			name:       "PostgreSQL",
			dbType:     "postgres",
			connString: pgConnString,
			secretKey:  "test_key",
		},
		{
			name:       "MySQL",
			dbType:     "mysql",
			connString: mysqlConnString,
			secretKey:  "test_key",
		},
		{
			name:       "bad connection string",
			dbType:     "",
			connString: "bad_connection_string",
			wantError:  true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			provider, err := NewInternalProvider(tc.connString, []byte(tc.secretKey))
			if tc.wantError {
				require.Error(t, err)
				return
			}

			require.NoError(t, err)

			err = provider.Set("test_key", "test_value")
			require.NoError(t, err)

			err = provider.Set("test_key2", "test_value2")
			require.NoError(t, err)

			secret, err := provider.Get("test_key")
			require.NoError(t, err)
			assert.Equal(t, "test_value", secret)

			err = provider.Delete("test_key")
			require.NoError(t, err)

			_, err = provider.Get("test_key")
			require.Error(t, err)

			// test List function
			keys, err := provider.List("")
			require.NoError(t, err)
			assert.Contains(t, keys, "test_key2")

			keys, err = provider.List("test_key")
			require.NoError(t, err)
			assert.Contains(t, keys, "test_key2")

			keys, err = provider.List("*")
			require.NoError(t, err)
			assert.Contains(t, keys, "test_key2")

			keys, err = provider.List("non_existent_prefix")
			require.NoError(t, err)
			assert.Empty(t, keys)
		})
	}
}

func setupTestContainers(t *testing.T) (pc testcontainers.Container, ps string, mc testcontainers.Container, ms string) {
	t.Helper()
	ctx := context.Background()

	// pgSQL container
	pgReq := testcontainers.ContainerRequest{
		Image:              "postgres:15",
		ExposedPorts:       []string{"5432/tcp"},
		HostConfigModifier: testport.Bind(t, "5432/tcp"),
		Env:                map[string]string{"POSTGRES_PASSWORD": "password"},
		WaitingFor:         wait.ForLog("database system is ready to accept connections").WithStartupTimeout(time.Minute),
	}
	pgContainer, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: pgReq,
		Started:          true,
	})
	require.NoError(t, err)

	pgHost, err := pgContainer.Host(ctx)
	require.NoError(t, err)
	pgPort, err := pgContainer.MappedPort(ctx, "5432")
	require.NoError(t, err)
	pgConnString := fmt.Sprintf("postgres://postgres:password@%s:%d/postgres?sslmode=disable", pgHost, pgPort.Num())

	// mySQL container
	mysqlReq := testcontainers.ContainerRequest{
		Image:              "mysql:8",
		ExposedPorts:       []string{"3306/tcp"},
		HostConfigModifier: testport.Bind(t, "3306/tcp"),
		Env:                map[string]string{"MYSQL_ROOT_PASSWORD": "password"},
		WaitingFor:         wait.ForLog("port: 3306  MySQL Community Server - GPL").WithStartupTimeout(time.Minute),
	}
	mysqlContainer, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: mysqlReq,
		Started:          true,
	})
	require.NoError(t, err)
	mysqlHost, err := mysqlContainer.Host(ctx)
	require.NoError(t, err)
	mysqlPort, err := mysqlContainer.MappedPort(ctx, "3306")
	require.NoError(t, err)
	mysqlConnString := fmt.Sprintf("root:password@tcp(%s:%d)/mysql", mysqlHost, mysqlPort.Num())

	return pgContainer, pgConnString, mysqlContainer, mysqlConnString
}

func TestNoOp_Get(t *testing.T) {
	p := &NoOpProvider{}
	_, err := p.Get("test_key")
	require.Error(t, err)
}
