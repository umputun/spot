package secrets

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/spot/pkg/secrets/mocks"
)

func TestAWSSecretsProvider_Get(t *testing.T) {
	a, err := NewAWSSecretsProvider("key", "secret", "region")
	require.NoError(t, err, "failed to create AWSSecretsProvider")

	sm := &mocks.SectretsManagerClient{
		GetSecretValueFunc: func(_ context.Context, params *secretsmanager.GetSecretValueInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error) {
			if *params.SecretId == "key1" {
				res := "test-secret"
				return &secretsmanager.GetSecretValueOutput{SecretString: &res}, nil
			}
			if *params.SecretId == "binary" {
				return &secretsmanager.GetSecretValueOutput{SecretBinary: []byte("binary-data")}, nil
			}
			return nil, errors.New("error 123")
		},
	}

	a.client = sm

	t.Run("secret found", func(t *testing.T) {
		secretValue, err := a.Get("key1")
		require.NoError(t, err, "Get method should not return an error")
		assert.Equal(t, "test-secret", secretValue, "Get method should return the correct secret value")
	})

	t.Run("secret not found", func(t *testing.T) {
		_, err := a.Get("key2")
		require.EqualError(t, err, "error reading aws secret for \"key2\": error 123")
	})

	t.Run("binary secret", func(t *testing.T) {
		_, err := a.Get("binary")
		require.EqualError(t, err, "aws secret \"binary\" has no string value, binary secrets are not supported")
	})
}

func TestNewAWSSecretsProvider_Credentials(t *testing.T) {
	tbl := []struct{ name, accessKey, secretKey, signedBy, err string }{
		{"default credentials", "", "", "env-key", ""},
		{"spot credentials", "spot-key", "spot-secret", "spot-key", ""},
		{"access key only", "spot-key", "", "", "static credentials are empty"},
		{"secret key only", "", "spot-secret", "", "static credentials are empty"},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			requests := make(chan string, 10)
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests <- r.Header.Get("Authorization")
				_, _ = w.Write([]byte(`{"SecretString":"val"}`))
			}))
			defer ts.Close()
			t.Setenv("AWS_ENDPOINT_URL_SECRETS_MANAGER", ts.URL)
			t.Setenv("AWS_IGNORE_CONFIGURED_ENDPOINT_URLS", "false")
			t.Setenv("AWS_USE_FIPS_ENDPOINT", "")
			t.Setenv("AWS_USE_DUALSTACK_ENDPOINT", "")
			t.Setenv("AWS_CA_BUNDLE", "")
			t.Setenv("AWS_DEFAULTS_MODE", "legacy")
			t.Setenv("AWS_ACCESS_KEY_ID", "env-key")
			t.Setenv("AWS_SECRET_ACCESS_KEY", "env-secret")
			t.Setenv("AWS_SESSION_TOKEN", "")
			t.Setenv("AWS_PROFILE", "")
			t.Setenv("AWS_CONFIG_FILE", filepath.Join(t.TempDir(), "config"))
			t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(t.TempDir(), "credentials"))

			p, err := NewAWSSecretsProvider(tt.accessKey, tt.secretKey, "us-east-1")
			require.NoError(t, err)
			val, err := p.Get("key1")
			if tt.err != "" {
				require.ErrorContains(t, err, tt.err)
				assert.Empty(t, requests, "no request sent")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "val", val)
			require.Len(t, requests, 1)
			assert.Contains(t, <-requests, "Credential="+tt.signedBy+"/")
		})
	}
}
