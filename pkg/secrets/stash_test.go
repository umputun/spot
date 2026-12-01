package secrets

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewStashProvider(t *testing.T) {
	tests := []struct {
		name, url, token string
		err              string
	}{
		{"valid", "https://stash.example.com", "tkn", ""},
		{"valid with path and trailing slash", "https://example.com/stash/", "tkn", ""},
		{"http url", "http://stash.example.com", "tkn", "stash url has to be a full https url"},
		{"no scheme", "stash.example.com", "tkn", "stash url has to be a full https url"},
		{"no host", "https://", "tkn", "stash url has to be a full https url"},
		{"unparsable url", "https://exa mple.com", "tkn", "stash url has to be a full https url"},
		{"empty url", "", "tkn", "stash url has to be a full https url"},
		{"query", "https://example.com/stash?x=marker", "tkn", "stash url can't have credentials, query or fragment"},
		{"empty query", "https://example.com/stash?", "tkn", "stash url can't have credentials, query or fragment"},
		{"fragment", "https://example.com/stash#marker", "tkn", "stash url can't have credentials, query or fragment"},
		{"credentials", "https://marker:marker@example.com", "tkn", "stash url can't have credentials, query or fragment"},
		{"empty token", "https://stash.example.com", "", "stash token is not set"},
		{"tab inside token", "https://stash.example.com", "tk\tn", ""},
		{"token with newline", "https://stash.example.com", "marker\n", "stash token has characters not allowed in a header"},
		{"token with carriage return", "https://stash.example.com", "marker\r", "stash token has characters not allowed in a header"},
		{"token with nul", "https://stash.example.com", "mark\x00er", "stash token has characters not allowed in a header"},
		{"token with delete", "https://stash.example.com", "marker\x7f", "stash token has characters not allowed in a header"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p, err := NewStashProvider(tc.url, tc.token)
			if tc.err != "" {
				require.EqualError(t, err, tc.err)
				return
			}
			require.NoError(t, err)
			assert.NotNil(t, p)
		})
	}
}

func TestStashProvider_Get(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Authorization") != "Bearer test-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.EscapedPath() {
		case "/kv/app/secrets/db", "/kv/history-service/db":
			_, _ = io.WriteString(w, "val$1\n")
		case "/kv/app/a%23b%20c%3F":
			_, _ = io.WriteString(w, "escaped")
		case "/kv/empty":
		case "/kv/redirect":
			http.Redirect(w, r, "/kv/app/secrets/db", http.StatusFound)
		case "/kv/zk":
			_, _ = io.WriteString(w, "$ZK$body-marker")
		case "/kv/max":
			_, _ = io.WriteString(w, strings.Repeat("x", stashMaxValueSize))
		case "/kv/oversized":
			_, _ = io.WriteString(w, strings.Repeat("body-marker", stashMaxValueSize/10))
		case "/kv/s400":
			http.Error(w, "body-marker", http.StatusBadRequest)
		case "/kv/s403":
			http.Error(w, "body-marker", http.StatusForbidden)
		case "/kv/s500":
			http.Error(w, "body-marker", http.StatusInternalServerError)
		default:
			http.Error(w, "body-marker", http.StatusNotFound)
		}
	}))
	defer srv.Close()

	tests := []struct {
		name, key, token string
		want             string
		requests         int32
		err              string
	}{
		{"value as is", "app/secrets/db", "test-token", "val$1\n", 1, ""},
		{"segments escaped", "app/a#b c?", "test-token", "escaped", 1, ""},
		{"reserved name as a prefix of a segment", "history-service/db", "test-token", "val$1\n", 1, ""},
		{"empty value", "empty", "test-token", "", 1, ""},
		{"value of the maximum size", "max", "test-token", strings.Repeat("x", stashMaxValueSize), 1, ""},
		{"oversized", "oversized", "test-token", "", 1, `value of stash key "oversized" is over 1048576 bytes`},
		{"client-encrypted value", "zk", "test-token", "", 1, `value of stash key "zk" is encrypted by the client`},
		{"redirect", "redirect", "test-token", "", 1, `can't get stash key "redirect": unexpected status 302`},
		{"400", "s400", "test-token", "", 1, `can't get stash key "s400": unexpected status 400`},
		{"401", "app/secrets/db", "bad-token", "", 1, `can't get stash key "app/secrets/db": unexpected status 401`},
		{"403", "s403", "test-token", "", 1, `can't get stash key "s403": unexpected status 403`},
		{"404", "missing", "test-token", "", 1, `can't get stash key "missing": unexpected status 404`},
		{"500", "s500", "test-token", "", 1, `can't get stash key "s500": unexpected status 500`},
		{"empty key", "", "test-token", "", 0, `stash key "" has an empty or relative segment`},
		{"leading slash", "/app/db", "test-token", "", 0, `stash key "/app/db" has an empty or relative segment`},
		{"trailing slash", "app/db/", "test-token", "", 0, `stash key "app/db/" has an empty or relative segment`},
		{"dot segment", "app/./db", "test-token", "", 0, `stash key "app/./db" has an empty or relative segment`},
		{"parent segment", "app/../db", "test-token", "", 0, `stash key "app/../db" has an empty or relative segment`},
		{"history route", "history/db", "test-token", "", 0, `stash key "history/db" starts with a reserved segment`},
		{"subscribe route", "subscribe/db", "test-token", "", 0, `stash key "subscribe/db" starts with a reserved segment`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			requests.Store(0)
			p, err := NewStashProvider(srv.URL+"/", tc.token)
			require.NoError(t, err)
			p.client.Transport = srv.Client().Transport

			value, err := p.Get(tc.key)
			assert.Equal(t, tc.requests, requests.Load())
			if tc.err != "" {
				require.EqualError(t, err, tc.err)
				assert.Empty(t, value)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, value)
		})
	}
}

func TestStashProvider_GetWithBasePath(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.URL.Path)
	}))
	defer srv.Close()

	for _, base := range []string{"/base/path", "/base/path/"} {
		t.Run(base, func(t *testing.T) {
			p, err := NewStashProvider(srv.URL+base, "test-token")
			require.NoError(t, err)
			p.client.Transport = srv.Client().Transport
			value, err := p.Get("app/db")
			require.NoError(t, err)
			assert.Equal(t, "/base/path/kv/app/db", value)
		})
	}
}

func TestStashProvider_GetBadCertificate(t *testing.T) {
	var conns atomic.Int32
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			conns.Add(1)
		}
	}
	srv.StartTLS()
	defer srv.Close()

	p, err := NewStashProvider(srv.URL, "test-token")
	require.NoError(t, err)
	_, err = p.Get("app/db")
	certErr, ok := errors.AsType[*tls.CertificateVerificationError](err)
	require.True(t, ok, "unexpected error %v", err)
	assert.NotNil(t, certErr)
	assert.Equal(t, int32(1), conns.Load())
	assert.NotContains(t, err.Error(), "test-token")
}

func TestStashProvider_GetRetry(t *testing.T) {
	respond := func(code int, body string) (*http.Response, error) {
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
	brokenBody := func() (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(io.MultiReader(strings.NewReader("body-marker"),
			errReader{err: io.ErrUnexpectedEOF}))}, nil
	}

	tests := []struct {
		name     string
		handler  func(attempt int, req *http.Request) (*http.Response, error)
		attempts int
		elapsed  time.Duration
		err      string
	}{
		{"502, 503 and 504, then a value", func(attempt int, _ *http.Request) (*http.Response, error) {
			if attempt <= 3 {
				return respond(http.StatusBadGateway+attempt-1, "body-marker")
			}
			return respond(http.StatusOK, "value")
		}, 4, 3 * time.Second, ""},
		{"transport error, then a value", func(attempt int, _ *http.Request) (*http.Response, error) {
			if attempt == 1 {
				return nil, errors.New("connection reset")
			}
			return respond(http.StatusOK, "value")
		}, 2, time.Second, ""},
		{"broken body, then a value", func(attempt int, _ *http.Request) (*http.Response, error) {
			if attempt == 1 {
				return brokenBody()
			}
			return respond(http.StatusOK, "value")
		}, 2, time.Second, ""},
		{"stuck request, then a value", func(attempt int, req *http.Request) (*http.Response, error) {
			if attempt == 1 {
				<-req.Context().Done()
				return nil, req.Context().Err()
			}
			return respond(http.StatusOK, "value")
		}, 2, 11 * time.Second, ""},
		{"deadline during a request", func(_ int, req *http.Request) (*http.Response, error) {
			<-req.Context().Done()
			return nil, req.Context().Err()
		}, 6, time.Minute, context.DeadlineExceeded.Error()},
		{"deadline between requests", func(int, *http.Request) (*http.Response, error) {
			time.Sleep(100 * time.Millisecond)
			return respond(http.StatusServiceUnavailable, "body-marker")
		}, 55, time.Minute, "unexpected status 503"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p, err := NewStashProvider("https://stash.example.com", "test-token")
				require.NoError(t, err)
				attempts := 0
				p.client.Transport = roundTripper(func(req *http.Request) (*http.Response, error) {
					attempts++
					return tc.handler(attempts, req)
				})

				start := time.Now()
				value, err := p.Get("app/db")
				assert.Equal(t, tc.elapsed, time.Since(start))
				assert.Equal(t, tc.attempts, attempts)
				if tc.err != "" {
					require.ErrorContains(t, err, `can't get stash key "app/db": `)
					require.ErrorContains(t, err, tc.err)
					assert.NotContains(t, err.Error(), "body-marker")
					assert.NotContains(t, err.Error(), "test-token")
					return
				}
				require.NoError(t, err)
				assert.Equal(t, "value", value)
			})
		})
	}
}

type roundTripper func(req *http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }
