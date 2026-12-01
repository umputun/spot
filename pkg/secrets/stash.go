package secrets

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-pkgz/repeater/v2"
)

const (
	stashTotalTimeout   = time.Minute
	stashAttemptTimeout = 10 * time.Second
	stashRetryDelay     = time.Second
	stashAttempts       = 120 // more than fits in stashTotalTimeout, so the deadline ends the retries
	stashMaxValueSize   = 1 << 20
)

// StashProvider is a provider for stash, github.com/umputun/stash
type StashProvider struct {
	baseURL string
	token   string
	client  *http.Client
}

// NewStashProvider creates a new stash provider. The url has to be https, with an optional path and
// nothing else, as the key is appended to it.
func NewStashProvider(baseURL, token string) (*StashProvider, error) {
	u, err := url.Parse(baseURL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, errors.New("stash url has to be a full https url")
	}
	if u.User != nil || strings.ContainsAny(baseURL, "?#") {
		return nil, errors.New("stash url can't have credentials, query or fragment")
	}
	if token == "" {
		return nil, errors.New("stash token is not set")
	}
	// net/http refuses such a header without sending anything, which looks like a temporary failure
	if strings.ContainsFunc(token, func(r rune) bool { return r < ' ' && r != '\t' || r == 0x7f }) {
		return nil, errors.New("stash token has characters not allowed in a header")
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &StashProvider{baseURL: strings.TrimSuffix(baseURL, "/"), token: token, client: client}, nil
}

// Get gets a secret from stash. Temporary failures are retried for up to a minute.
// Values encrypted by a stash client are refused, as spot can't decrypt them.
func (p *StashProvider) Get(key string) (string, error) {
	location, err := p.location(key)
	if err != nil {
		return "", err
	}

	ctx, cancel := context.WithTimeout(context.Background(), stashTotalTimeout)
	defer cancel()

	var value string
	rep := repeater.NewFixed(stashAttempts, stashRetryDelay)
	rep.SetErrorClassifier(p.retryable)
	if err := rep.Do(ctx, func() (e error) { value, e = p.fetch(ctx, location); return e }); err != nil {
		// on the deadline Do returns the context error, the reason of the failure is in stats
		return "", fmt.Errorf("can't get stash key %q: %w", key, rep.Stats().LastError)
	}

	if len(value) > stashMaxValueSize {
		return "", fmt.Errorf("value of stash key %q is over %d bytes", key, stashMaxValueSize)
	}
	if strings.HasPrefix(value, "$ZK$") {
		return "", fmt.Errorf("value of stash key %q is encrypted by the client", key)
	}
	return value, nil
}

// fetch makes a single request. It returns up to one byte over the size limit, for the caller to detect it.
func (p *StashProvider) fetch(ctx context.Context, location string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, stashAttemptTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, location, http.NoBody)
	if err != nil {
		return "", fmt.Errorf("can't make request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+p.token)

	resp, err := p.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", stashStatusError{code: resp.StatusCode}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, stashMaxValueSize+1))
	if err != nil {
		return "", fmt.Errorf("can't read response: %w", err)
	}
	return string(body), nil
}

// location returns the url of the key. Keys that would reach another stash route are refused.
func (p *StashProvider) location(key string) (string, error) {
	segments := strings.Split(key, "/")
	if segments[0] == "history" || segments[0] == "subscribe" {
		return "", fmt.Errorf("stash key %q starts with a reserved segment", key)
	}
	for i, s := range segments {
		if s == "" || s == "." || s == ".." {
			return "", fmt.Errorf("stash key %q has an empty or relative segment", key)
		}
		segments[i] = url.PathEscape(s)
	}
	return p.baseURL + "/kv/" + strings.Join(segments, "/"), nil
}

func (p *StashProvider) retryable(err error) bool {
	if statusErr, ok := errors.AsType[stashStatusError](err); ok {
		switch statusErr.code {
		case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return true
		}
		return false
	}
	_, badCert := errors.AsType[*tls.CertificateVerificationError](err)
	return !badCert
}

// stashStatusError is a response with a status other than 200
type stashStatusError struct {
	code int
}

// Error returns the status only, the body may hold sensitive data
func (e stashStatusError) Error() string {
	return fmt.Sprintf("unexpected status %d", e.code)
}
