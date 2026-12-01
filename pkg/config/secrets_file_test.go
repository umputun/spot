package config

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/spot/pkg/config/mocks"
)

func TestSecretsFileInternal_Render(t *testing.T) {
	tbl := []struct{ name, val, field, want string }{
		{"plain", "value", "", `A="value"`},
		{"spaces and hash", " a # b ", "", `A=" a # b "`},
		{"single quote", "it's", "", `A="it's"`},
		{"double quote", `a"b`, "", `A="a\"b"`},
		{"backslash", `a\nb\`, "", `A="a\\nb\\"`},
		{"dollar", "$HOME ${X} $$", "", `A="\$HOME \${X} \$\$"`},
		{"all escapes", `\"$`, "", `A="\\\"\$"`},
		{"multiline", "line1\nline2\n", "", "A=\"line1\nline2\n\""},
		{"unicode", "пароль", "", `A="пароль"`},
		{"json without field", `{"id":"1"}`, "", `A="{\"id\":\"1\"}"`},
		{"field", `{"id":"AKIA","secret":"x$y"}`, "secret", `A="x\$y"`},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			sf := SecretsFileInternal{Vars: []SecretsFileVar{{Name: "A", Key: "k", Field: tt.field}}}
			res, err := sf.Render(func(string) (string, error) { return tt.val, nil })
			require.NoError(t, err)
			assert.Equal(t, tt.want+"\n", string(res))
		})
	}

	t.Run("list order kept", func(t *testing.T) {
		sf := SecretsFileInternal{Vars: []SecretsFileVar{{Name: "Z", Key: "k1"}, {Name: "A", Key: "k2"}, {Name: "M", Key: "k1"}}}
		res, err := sf.Render(func(key string) (string, error) { return "val-" + key, nil })
		require.NoError(t, err)
		assert.Equal(t, "Z=\"val-k1\"\nA=\"val-k2\"\nM=\"val-k1\"\n", string(res))
	})
}

func TestSecretsFileInternal_RenderFailed(t *testing.T) {
	tbl := []struct{ name, val, field, err string }{
		{"empty value", "", "", "value is empty"},
		{"not json", "marker", "f", `value is not a json object, can't get field "f"`},
		{"broken json", `{"f":"marker`, "f", `value is not a json object, can't get field "f"`},
		{"json array", `["marker"]`, "f", `value is not a json object, can't get field "f"`},
		{"json null", "null", "f", `value is not a json object, can't get field "f"`},
		{"no field", `{"x":"marker"}`, "f", `value has no string field "f"`},
		{"number field", `{"f":12345,"x":"marker"}`, "f", `value has no string field "f"`},
		{"null field", `{"f":null,"x":"marker"}`, "f", `value has no string field "f"`},
		{"object field", `{"f":{"x":"marker"}}`, "f", `value has no string field "f"`},
		{"empty field", `{"f":"","x":"marker"}`, "f", "value is empty"},
		{"nul byte", "mark\x00er", "", "value has a NUL byte"},
		{"nul byte in field", `{"f":"mark\u0000er"}`, "f", "value has a NUL byte"},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			sf := SecretsFileInternal{Vars: []SecretsFileVar{{Name: "A", Key: "k", Field: tt.field}}}
			res, err := sf.Render(func(string) (string, error) { return tt.val, nil })
			require.EqualError(t, err, `variable "A", secret "k": `+tt.err)
			assert.Nil(t, res)
		})
	}

	t.Run("read error", func(t *testing.T) {
		readErr := errors.New("oh my")
		sf := SecretsFileInternal{Vars: []SecretsFileVar{{Name: "A", Key: "k"}}}
		_, err := sf.Render(func(string) (string, error) { return "", readErr })
		require.ErrorIs(t, err, readErr)
		require.EqualError(t, err, `variable "A", secret "k": oh my`)
	})
}

func TestLazySecrets_get(t *testing.T) {
	newLazy := func(get func(key string) (string, error)) *lazySecrets {
		return &lazySecrets{provider: &mocks.SecretsProviderMock{GetFunc: get}, reads: map[string]func() (string, error){}}
	}

	t.Run("one read per key with concurrent callers", func(t *testing.T) {
		var calls atomic.Int32
		l := newLazy(func(key string) (string, error) {
			calls.Add(1)
			return "val-" + key, nil
		})
		type result struct {
			key, val string
			err      error
		}
		results := make(chan result, 40)
		var wg sync.WaitGroup
		for range 20 {
			for _, key := range []string{"k1", "k2"} {
				wg.Go(func() {
					val, err := l.get(key)
					results <- result{key, val, err}
				})
			}
		}
		wg.Wait()
		close(results)
		for res := range results {
			require.NoError(t, res.err)
			assert.Equal(t, "val-"+res.key, res.val)
		}
		assert.Equal(t, int32(2), calls.Load())
	})

	t.Run("error cached", func(t *testing.T) {
		var calls atomic.Int32
		l := newLazy(func(string) (string, error) {
			calls.Add(1)
			return "", errors.New("oh my")
		})
		for range 3 {
			_, err := l.get("k1")
			require.EqualError(t, err, "oh my")
		}
		assert.Equal(t, int32(1), calls.Load())
	})

	t.Run("slow read does not block other keys", func(t *testing.T) {
		started, release := make(chan struct{}), make(chan struct{})
		l := newLazy(func(key string) (string, error) {
			if key == "slow" {
				close(started)
				<-release
			}
			return key, nil
		})
		done := make(chan string)
		go func() {
			val, _ := l.get("slow")
			done <- val
		}()
		<-started
		fast := make(chan string, 1)
		go func() {
			val, _ := l.get("fast")
			fast <- val
		}()
		select {
		case val := <-fast:
			assert.Equal(t, "fast", val)
		case <-time.After(5 * time.Second):
			assert.Fail(t, "a slow read blocks other keys")
		}
		close(release)
		assert.Equal(t, "slow", <-done)
	})
}
