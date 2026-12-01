package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
)

// SecretsFileInternal defines secrets_file command, implemented internally
type SecretsFileInternal struct {
	Dest   string           `yaml:"dst" toml:"dst"`                           // absolute path of the file on the remote host
	Format string           `yaml:"format,omitempty" toml:"format,omitempty"` // plain, compose or shell, empty means plain
	Vars   []SecretsFileVar `yaml:"vars" toml:"vars"`                         // variables of the file, in order
}

// SecretsFileVar defines a single variable of secrets_file
type SecretsFileVar struct {
	Name  string `yaml:"name" toml:"name"`   // variable name
	Key   string `yaml:"key" toml:"key"`     // key in the secrets provider
	Field string `yaml:"field" toml:"field"` // field of the value, for a value with a json object
}

// composeQuoter escapes a value for a double-quoted string of a compose env file
var composeQuoter = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`)

// plainValueRe limits unquoted values to characters that docker, bash, dash and node take literally
var plainValueRe = regexp.MustCompile(`^[A-Za-z0-9_./:@%+,=-]+$`)

// Render makes an env file, reading values with get. A missing or empty value is an error.
func (s SecretsFileInternal) Render(get func(key string) (string, error)) ([]byte, error) {
	var buf bytes.Buffer
	for _, v := range s.Vars {
		val, err := s.value(v, get)
		if err != nil {
			return nil, fmt.Errorf("variable %q, secret %q: %w", v.Name, v.Key, err)
		}
		if val, err = s.encode(val); err != nil {
			return nil, fmt.Errorf("variable %q, secret %q: %w", v.Name, v.Key, err)
		}
		buf.WriteString(v.Name + "=" + val + "\n")
	}
	return buf.Bytes(), nil
}

func (s SecretsFileInternal) encode(val string) (string, error) {
	switch s.Format {
	case "", "plain":
		if !plainValueRe.MatchString(val) {
			return "", fmt.Errorf("value has characters not allowed in plain format, " +
				"use compose for docker compose or shell for bash and dash")
		}
		return val, nil
	case "compose":
		return `"` + composeQuoter.Replace(val) + `"`, nil
	case "shell":
		return "'" + strings.ReplaceAll(val, "'", `'\''`) + "'", nil
	default:
		return "", fmt.Errorf("unknown format %q", s.Format)
	}
}

// value never wraps json errors, as they can quote the secret.
func (s SecretsFileInternal) value(v SecretsFileVar, get func(key string) (string, error)) (string, error) {
	val, err := get(v.Key)
	if err != nil {
		return "", err
	}
	if v.Field != "" {
		var obj map[string]any
		if json.Unmarshal([]byte(val), &obj) != nil || obj == nil {
			return "", fmt.Errorf("value is not a json object, can't get field %q", v.Field)
		}
		field, ok := obj[v.Field].(string)
		if !ok {
			return "", fmt.Errorf("value has no string field %q", v.Field)
		}
		val = field
	}
	if val == "" {
		return "", fmt.Errorf("value is empty")
	}
	if strings.ContainsRune(val, 0) { // an environment variable can't hold it, so the container would not start
		return "", fmt.Errorf("value has a NUL byte")
	}
	return val, nil
}

// lazySecrets reads secrets on demand, each key once, so all hosts get the same value within a run.
type lazySecrets struct {
	provider SecretsProvider
	mu       sync.Mutex
	reads    map[string]func() (string, error)
}

func (l *lazySecrets) get(key string) (string, error) {
	l.mu.Lock()
	read, ok := l.reads[key]
	if !ok {
		read = sync.OnceValues(func() (string, error) { return l.provider.Get(key) })
		l.reads[key] = read
	}
	l.mu.Unlock() // not held during the read, it can take a while and shouldn't block other keys
	return read()
}
