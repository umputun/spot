package config

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/spot/pkg/config/mocks"
	"github.com/umputun/spot/pkg/secrets"
)

func TestPlaybook_New(t *testing.T) {

	t.Run("good file", func(t *testing.T) {
		c, err := New("testdata/f1.yml", nil, nil)
		require.NoError(t, err)
		t.Logf("%+v", c)
		assert.Len(t, c.Tasks, 1, "single task")
		assert.Equal(t, "umputun", c.User, "user")
		assert.Equal(t, "/bin/sh", c.Tasks[0].Commands[0].SSHShell, "ssh shell")
		expShell := os.Getenv("SHELL")
		if expShell == "" {
			expShell = "/bin/sh"
		}
		assert.Equal(t, expShell, c.Tasks[0].Commands[0].LocalShell, "local shell")

		tsk := c.Tasks[0]
		assert.Len(t, tsk.Commands, 5, "5 commands")
		assert.Equal(t, "deploy-remark42", tsk.Name, "task name")
	})

	t.Run("good toml file", func(t *testing.T) {
		c, err := New("testdata/f1.toml", nil, nil)
		require.NoError(t, err)
		t.Logf("%+v", c)
		assert.Len(t, c.Tasks, 1, "single task")
		assert.Equal(t, "umputun", c.User, "user")

		tsk := c.Tasks[0]
		assert.Len(t, tsk.Commands, 5, "5 commands")
		assert.Equal(t, "deploy-remark42", tsk.Name, "task name")
	})

	t.Run("inventory from env", func(t *testing.T) {
		err := os.Setenv("SPOT_INVENTORY", "testdata/hosts-with-groups.yml")
		require.NoError(t, err)
		defer os.Unsetenv("SPOT_INVENTORY")

		c, err := New("testdata/f1.yml", nil, nil)
		require.NoError(t, err)
		require.NotNil(t, c.inventory)
		assert.Len(t, c.inventory.Groups["all"], 7, "7 hosts in inventory")
		assert.Len(t, c.inventory.Groups["gr2"], 3, "3 hosts in gr2 group")
		assert.Equal(t, Destination{Name: "h5", Host: "h5.example.com", Port: 2233, User: "umputun"}, c.inventory.Groups["gr2"][0])
	})

	t.Run("inventory from playbook", func(t *testing.T) {
		c, err := New("testdata/playbook-with-inventory.yml", nil, nil)
		require.NoError(t, err)
		require.NotNil(t, c.inventory)
		assert.Len(t, c.inventory.Groups["all"], 5, "5 hosts in inventory")
		assert.Equal(t, Destination{Name: "h2", Host: "h2.example.com", Port: 2233, User: "umputun"},
			c.inventory.Groups["all"][0])
	})

	t.Run("inventory from overrides", func(t *testing.T) {
		c, err := New("testdata/f1.yml", &Overrides{Inventory: "testdata/hosts-with-groups.yml"}, nil)
		require.NoError(t, err)
		require.NotNil(t, c.inventory)
		assert.Len(t, c.inventory.Groups["all"], 7, "7 hosts in inventory")
		assert.Len(t, c.inventory.Groups["gr2"], 3, "3 hosts in gr2 group")
		assert.Equal(t, Destination{Name: "h5", Host: "h5.example.com", Port: 2233, User: "umputun"}, c.inventory.Groups["gr2"][0])
	})

	t.Run("inventory from overrides with env and playbook", func(t *testing.T) {
		err := os.Setenv("SPOT_INVENTORY", "testdata/inventory_env.yml")
		require.NoError(t, err)
		defer os.Unsetenv("SPOT_INVENTORY")

		c, err := New("testdata/playbook-with-inventory.yml", &Overrides{Inventory: "testdata/hosts-without-groups.yml"}, nil)
		require.NoError(t, err)
		require.NotNil(t, c.inventory)
		assert.Len(t, c.inventory.Groups["all"], 5, "5 hosts in inventory")
	})

	t.Run("adhoc mode", func(t *testing.T) {
		c, err := New("no-such-thing", &Overrides{AdHocCommand: "echo 123", User: "umputun"}, nil)
		require.NoError(t, err)
		assert.Empty(t, c.Tasks, "empty config, no task just overrides")
	})

	t.Run("incorrectly formatted file", func(t *testing.T) {
		_, err := New("testdata/bad-format.yml", nil, nil)
		assert.ErrorContains(t, err, " can't unmarshal yaml playbook (full mode) testdata/bad-format.yml")
	})

	t.Run("bad field in the full playbook", func(t *testing.T) {
		_, err := New("testdata/bad-field.yml", nil, nil)
		assert.ErrorContains(t, err, " field tragets not found")
	})

	t.Run("bad field in the simplified playbook", func(t *testing.T) {
		_, err := New("testdata/bad-field-simple.yml", nil, nil)
		assert.ErrorContains(t, err, "can't unmarshal yaml playbook (simple mode) testdata/bad-field-simple.yml: failed to decode field \"copy\"", err.Error())
	})

	t.Run("missing file", func(t *testing.T) {
		_, err := New("testdata/bad.yml", nil, nil)
		assert.EqualError(t, err, "open testdata/bad.yml: no such file or directory")
	})

	t.Run("missing task name", func(t *testing.T) {
		_, err := New("testdata/no-task-name.yml", nil, nil)
		require.ErrorContains(t, err, "task name is required")
	})

	t.Run("duplicate task name", func(t *testing.T) {
		_, err := New("testdata/dup-task-name.yml", nil, nil)
		require.ErrorContains(t, err, `duplicate task name "deploy"`)
	})

	t.Run("simple playbook with inventory", func(t *testing.T) {
		c, err := New("testdata/simple-playbook.yml", nil, nil)
		require.NoError(t, err)
		assert.Len(t, c.Tasks, 1, "1 task")
		assert.Equal(t, "default", c.Tasks[0].Name, "task name")
		assert.Len(t, c.Tasks[0].Commands, 5, "5 commands")

		assert.Len(t, c.Targets, 1)
		assert.Equal(t, []string{"name1", "name2"}, c.Targets["default"].Names)
		assert.Equal(t, []Destination{{Host: "127.0.0.1", Port: 2222}}, c.Targets["default"].Hosts)
	})

	t.Run("simple playbook without inventory", func(t *testing.T) {
		c, err := New("testdata/simple-playbook-no-inventory.yml", nil, nil)
		require.NoError(t, err)
		assert.Len(t, c.Tasks, 1, "1 task")
		assert.Equal(t, "default", c.Tasks[0].Name, "task name")
		assert.Len(t, c.Tasks[0].Commands, 5, "5 commands")

		assert.Len(t, c.Targets, 1)
		assert.Empty(t, c.Targets["default"].Names)
		assert.Equal(t, []Destination{{Host: "name1", Port: 22}, {Host: "192.168.1.1", Port: 22},
			{Host: "127.0.0.1", Port: 2222}}, c.Targets["default"].Hosts)
	})

	t.Run("simple playbook with a single target set", func(t *testing.T) {
		c, err := New("testdata/simple-playbook-single-target.yml", nil, nil)
		require.NoError(t, err)
		require.Len(t, c.Tasks, 1, "1 task")
		assert.Equal(t, "default", c.Tasks[0].Name, "task name")
		assert.Len(t, c.Tasks[0].Commands, 5, "5 commands")

		assert.Len(t, c.Targets, 1)
		assert.Empty(t, c.Targets["default"].Names)
		assert.Equal(t, []Destination{{Host: "127.0.0.1", Port: 2222}}, c.Targets["default"].Hosts)
	})

	assertSimpleOptions := func(t *testing.T, c *PlayBook) {
		t.Helper()
		require.Len(t, c.Tasks, 1, "1 task")
		require.Len(t, c.Tasks[0].Commands, 2, "2 commands")
		assert.Equal(t, "deploy", c.User, "top-level user carried through")
		assert.Equal(t, "/keys/id_rsa", c.SSHKey, "top-level ssh_key carried through")
		for _, cmd := range c.Tasks[0].Commands {
			assert.True(t, cmd.Options.Sudo, "sudo propagated to %q", cmd.Name)
			assert.True(t, cmd.Options.IgnoreErrors, "ignore_errors propagated to %q", cmd.Name)
			assert.Equal(t, "/bin/bash", cmd.SSHShell, "ssh_shell carried through to %q", cmd.Name)
			assert.Equal(t, "/var/tmp", cmd.SSHTempDir, "ssh_temp carried through to %q", cmd.Name)
			assert.Equal(t, "/bin/zsh", cmd.LocalShell, "local_shell carried through to %q", cmd.Name)
		}
	}

	t.Run("simple playbook with top-level options and shell fields (yaml)", func(t *testing.T) {
		c, err := New("testdata/simple-playbook-options.yml", nil, nil)
		require.NoError(t, err)
		assertSimpleOptions(t, c)
	})

	t.Run("simple playbook with top-level options and shell fields (toml)", func(t *testing.T) {
		c, err := New("testdata/simple-playbook-options.toml", nil, nil)
		require.NoError(t, err)
		assertSimpleOptions(t, c)
	})

	t.Run("simple playbook overrides still win over copied top-level values", func(t *testing.T) {
		c, err := New("testdata/simple-playbook-options.yml", &Overrides{SSHShell: "/bin/dash"}, nil)
		require.NoError(t, err)
		require.Len(t, c.Tasks, 1)
		for _, cmd := range c.Tasks[0].Commands {
			assert.Equal(t, "/bin/dash", cmd.SSHShell, "override ssh_shell should win over the playbook value")
		}
	})

	t.Run("playbook with secrets", func(t *testing.T) {
		secProvider := &mocks.SecretsProviderMock{
			GetFunc: func(key string) (string, error) {
				switch key {
				case "SEC1":
					return "VAL1", nil
				case "SEC2":
					return "VAL2", nil
				case "SEC11":
					return "VAL11", nil
				case "SEC12":
					return "VAL12", nil
				default:
					return "", fmt.Errorf("unknown secret key %q", key)
				}
			},
		}

		p, err := New("testdata/playbook-with-secrets.yml", nil, secProvider)
		require.NoError(t, err)
		assert.Len(t, p.Tasks, 1, "1 task")
		assert.Equal(t, "deploy-remark42", p.Tasks[0].Name, "task name")
		assert.Len(t, p.Tasks[0].Commands, 5, "5 commands")

		assert.Equal(t, map[string]string{"SEC1": "VAL1", "SEC11": "VAL11", "SEC12": "VAL12", "SEC2": "VAL2"},
			p.secrets, "Secrets map for all Secrets")

		tsk, err := p.Task("deploy-remark42")
		require.NoError(t, err)
		assert.Len(t, tsk.Commands, 5)
		assert.Equal(t, "docker", tsk.Commands[4].Name)
		assert.Equal(t, map[string]string{"SEC1": "VAL1", "SEC11": "VAL11", "SEC12": "VAL12", "SEC2": "VAL2"}, tsk.Commands[4].Secrets)
		assert.Equal(t, []string{"VAL1", "VAL11", "VAL12", "VAL2"}, p.AllSecretValues())
	})

	t.Run("playbook with options", func(t *testing.T) {
		secProvider := &mocks.SecretsProviderMock{
			GetFunc: func(key string) (string, error) {
				switch key {
				case "SEC1":
					return "VAL1", nil
				case "SEC2":
					return "VAL2", nil
				case "SEC11":
					return "VAL11", nil
				case "SEC12":
					return "VAL12", nil
				default:
					return "", fmt.Errorf("unknown secret key %q", key)
				}
			},
		}

		p, err := New("testdata/playbook-with-task-opts.yml", nil, secProvider)
		require.NoError(t, err)
		assert.Len(t, p.Tasks, 1, "1 task")
		assert.Equal(t, "deploy-remark42", p.Tasks[0].Name, "task name")
		assert.Len(t, p.Tasks[0].Commands, 5, "5 commands")

		assert.Equal(t, map[string]string{"SEC1": "VAL1", "SEC11": "VAL11", "SEC12": "VAL12", "SEC2": "VAL2"},
			p.secrets, "Secrets map for all Secrets")

		tsk, err := p.Task("deploy-remark42")
		require.NoError(t, err)
		assert.Len(t, tsk.Commands, 5)
		assert.Equal(t, "docker", tsk.Commands[4].Name)
		assert.Equal(t, map[string]string{"SEC1": "VAL1", "SEC11": "VAL11", "SEC12": "VAL12", "SEC2": "VAL2"}, tsk.Commands[4].Secrets)
		assert.Equal(t, []string{"VAL1", "VAL11", "VAL12", "VAL2"}, p.AllSecretValues())

		assert.Equal(t, CmdOptions{IgnoreErrors: true, NoAuto: true, SudoPassword: "TASK_PASS",
			Secrets: []string{"SEC11", "SEC12"}}, p.Tasks[0].Commands[0].Options)
		assert.Equal(t, CmdOptions{IgnoreErrors: true, NoAuto: true, SudoPassword: "TASK_PASS",
			Secrets: []string{"SEC11", "SEC12"}}, p.Tasks[0].Commands[1].Options)
		assert.Equal(t, CmdOptions{IgnoreErrors: true, NoAuto: true, Local: true, SudoPassword: "TASK_PASS",
			Secrets: []string{"SEC11", "SEC12"}}, p.Tasks[0].Commands[2].Options)
		assert.Equal(t, CmdOptions{IgnoreErrors: true, NoAuto: true, Local: false, Sudo: true, SudoPassword: "TASK_PASS",
			Secrets: []string{"SEC11", "SEC12"}}, p.Tasks[0].Commands[3].Options)
		assert.Equal(t, CmdOptions{IgnoreErrors: true, NoAuto: true, Local: false, Sudo: false, SudoPassword: "CMD_PASS",
			Secrets: []string{"SEC1", "SEC2", "SEC11", "SEC12"}}, p.Tasks[0].Commands[4].Options)
	})

	t.Run("playbook prohibited all target", func(t *testing.T) {
		_, err := New("testdata/playbook-with-all-group.yml", nil, nil)
		require.ErrorContains(t, err, "config testdata/playbook-with-all-group.yml is invalid: target \"all\" is reserved for all hosts")
	})

	t.Run("playbook with custom ssh shell set", func(t *testing.T) {
		c, err := New("testdata/with-ssh-shell.yml", nil, nil)
		require.NoError(t, err)
		t.Logf("%+v", c)
		assert.Len(t, c.Tasks, 1, "single task")
		assert.Equal(t, "umputun", c.User, "user")
		assert.Equal(t, "/bin/bash", c.Tasks[0].Commands[0].SSHShell, "remote ssh shell")
		assert.Equal(t, "/bin/xxx", c.Tasks[0].Commands[0].LocalShell, "local local shell")

		tsk := c.Tasks[0]
		assert.Len(t, tsk.Commands, 6, "6 commands")
		assert.Equal(t, "deploy-remark42", tsk.Name, "task name")
	})

	t.Run("playbook with custom shell overrides", func(t *testing.T) {
		c, err := New("testdata/with-ssh-shell.yml", &Overrides{SSHShell: "/bin/zsh"}, nil)
		require.NoError(t, err)
		t.Logf("%+v", c)
		assert.Len(t, c.Tasks, 1, "single task")
		assert.Equal(t, "umputun", c.User, "user")
		assert.Equal(t, "/bin/zsh", c.Tasks[0].Commands[0].SSHShell, "remote ssh shell")

		tsk := c.Tasks[0]
		assert.Len(t, tsk.Commands, 6, "6 commands")
		assert.Equal(t, "deploy-remark42", tsk.Name, "task name")
	})
}

func TestPlayBook_Task(t *testing.T) {

	t.Run("not-found", func(t *testing.T) {
		c, err := New("testdata/f1.yml", nil, nil)
		require.NoError(t, err)
		_, err = c.Task("no-such-task")
		assert.EqualError(t, err, `task "no-such-task" not found`)
	})

	t.Run("found", func(t *testing.T) {
		c, err := New("testdata/f1.yml", nil, nil)
		require.NoError(t, err)
		tsk, err := c.Task("deploy-remark42")
		require.NoError(t, err)
		assert.Len(t, tsk.Commands, 5)
		assert.Equal(t, "deploy-remark42", tsk.Name)
	})

	t.Run("adhoc", func(t *testing.T) {
		c, err := New("", &Overrides{AdHocCommand: "echo 123", User: "umputun"}, nil)
		require.NoError(t, err)
		tsk, err := c.Task("ad-hoc")
		require.NoError(t, err)
		assert.Len(t, tsk.Commands, 1)
		assert.Equal(t, "ad-hoc", tsk.Name)
		assert.Equal(t, "echo 123", tsk.Commands[0].Script)
		assert.Equal(t, "/bin/sh", tsk.Commands[0].SSHShell)
	})

	t.Run("adhoc with custom shell", func(t *testing.T) {
		c, err := New("", &Overrides{AdHocCommand: "echo 123", User: "umputun", SSHShell: "/bin/zsh"}, nil)
		require.NoError(t, err)
		tsk, err := c.Task("ad-hoc")
		require.NoError(t, err)
		assert.Len(t, tsk.Commands, 1)
		assert.Equal(t, "ad-hoc", tsk.Name)
		assert.Equal(t, "echo 123", tsk.Commands[0].Script)
		assert.Equal(t, "/bin/zsh", tsk.Commands[0].SSHShell)
	})
}

func TestPlayBook_TasksByTag(t *testing.T) {
	p := &PlayBook{
		Tasks: []Task{
			{Name: "deploy-app", Tags: []string{"deploy", "prod"}},
			{Name: "deploy-db", Tags: []string{"deploy", "prod"}},
			{Name: "test", Tags: []string{"test"}},
			{Name: "no-tags"},
		},
	}

	t.Run("matching tag", func(t *testing.T) {
		result := p.TasksByTag("deploy")
		assert.Equal(t, []string{"deploy-app", "deploy-db"}, result)
	})

	t.Run("single match", func(t *testing.T) {
		result := p.TasksByTag("test")
		assert.Equal(t, []string{"test"}, result)
	})

	t.Run("no match", func(t *testing.T) {
		result := p.TasksByTag("nonexistent")
		assert.Empty(t, result)
	})

	t.Run("case insensitive", func(t *testing.T) {
		result := p.TasksByTag("DEPLOY")
		assert.Equal(t, []string{"deploy-app", "deploy-db"}, result)
	})

	t.Run("preserves playbook order", func(t *testing.T) {
		result := p.TasksByTag("prod")
		assert.Equal(t, []string{"deploy-app", "deploy-db"}, result)
	})
}

func TestPlayBook_TaskOverrideEnv(t *testing.T) {
	c, err := New("testdata/f1.yml", nil, nil)
	require.NoError(t, err)

	c.overrides = &Overrides{
		Environment: map[string]string{"k1": "v1", "k2": "v2"},
	}

	tsk, err := c.Task("deploy-remark42")
	require.NoError(t, err)
	assert.Len(t, tsk.Commands, 5)
	assert.Equal(t, "deploy-remark42", tsk.Name)
	cmd := tsk.Commands[2]
	assert.Equal(t, "some local command", cmd.Name)
	assert.Equal(t, "v1", cmd.Environment["k1"])
	assert.Equal(t, "v2", cmd.Environment["k2"])
}

func TestPlayBook_CapturedVars(t *testing.T) {
	p := PlayBook{Tasks: []Task{{Name: "t1", Commands: []Cmd{{Name: "c1", Environment: map[string]string{"SET": "mine"}}, {Name: "c2"}}}},
		overrides: &Overrides{Environment: map[string]string{"OVER": "cli"}}}
	p.UpdateRegisteredVars(map[string]string{"SET": "out", "OVER": "out", "NEW": "out"})

	tsk, err := p.Task("t1")
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"SET": "mine", "OVER": "cli", "NEW": "out"}, tsk.Commands[0].Environment)
	assert.Equal(t, map[string]bool{"NEW": true}, tsk.Commands[0].Captured)
	assert.Equal(t, map[string]string{"SET": "out", "OVER": "cli", "NEW": "out"}, tsk.Commands[1].Environment)
	assert.Equal(t, map[string]bool{"SET": true, "NEW": true}, tsk.Commands[1].Captured)
}

func TestTargetHosts(t *testing.T) {
	p := &PlayBook{
		User: "defaultuser",
		Targets: map[string]Target{
			"target1": {Name: "target1", Hosts: []Destination{{Host: "host1.example.com", Port: 22}}},
			"target2": {Name: "target2", Groups: []string{"group1"}},
			"target3": {Name: "target3", Groups: []string{"group1"},
				Hosts: []Destination{{Host: "host4.example.com", Port: 22, Name: "host4", Tags: []string{"tag4"}, User: "user4"}},
			},
			"target4":      {Name: "target4", Groups: []string{"group1"}, Names: []string{"host3"}},
			"target5":      {Name: "target5", Tags: []string{"tag1"}},
			"target-empty": {Name: "target-empty", Groups: []string{"empty-group", "gpu-nodes"}},
		},
		inventory: &InventoryData{
			Groups: map[string][]Destination{
				"all": {
					{Host: "host1.example.com", Port: 22, User: "user1"},
					{Host: "host1.example.com", Port: 22, User: "user1"}, // intentionally duplicated
					{Host: "host2.example.com", Port: 22, User: "defaultuser", Name: "host2", Tags: []string{"tag1"}},
					{Host: "host3.example.com", Port: 22, User: "defaultuser", Name: "host3", Tags: []string{"tag1", "tag2"}},
				},
				"group1": {
					{Host: "host2.example.com", Port: 2222, User: "defaultuser", Name: "host2", Tags: []string{"tag1"}},
				},
				"empty-group": {}, // empty group
				"gpu-nodes":   {}, // empty group
			},
			Hosts: []Destination{
				{Host: "host3.example.com", Port: 22, Name: "host3", Tags: []string{"tag1", "tag2"}},
			},
		},
	}

	testCases := []struct {
		name        string
		targetName  string
		overrides   *Overrides
		expected    []Destination
		expectError bool
	}{
		{
			"target with hosts", "target1", nil,
			[]Destination{{Host: "host1.example.com", Port: 22, User: "defaultuser"}},
			false,
		},
		{
			"target with groups", "target2", nil,
			[]Destination{{Host: "host2.example.com", Port: 2222, User: "defaultuser", Name: "host2", Tags: []string{"tag1"}}},
			false,
		},
		{
			"target with both hosts and group", "target3", nil,
			[]Destination{
				{Name: "host4", Host: "host4.example.com", Port: 22, User: "user4", Tags: []string{"tag4"}},
				{Host: "host2.example.com", Port: 2222, User: "defaultuser", Name: "host2", Tags: []string{"tag1"}}},
			false,
		},
		{
			"target with both group and name", "target4", nil,
			[]Destination{
				{Name: "host3", Host: "host3.example.com", Port: 22, User: "defaultuser", Tags: []string{"tag1", "tag2"}},
				{Name: "host2", Host: "host2.example.com", Port: 2222, User: "defaultuser", Tags: []string{"tag1"}}},
			false,
		},
		{
			"target with tag", "target5", nil,
			[]Destination{
				{Name: "host2", Host: "host2.example.com", Port: 22, User: "defaultuser", Tags: []string{"tag1"}},
				{Name: "host3", Host: "host3.example.com", Port: 22, User: "defaultuser", Tags: []string{"tag1", "tag2"}}},
			false,
		},
		{
			"target as group from inventory", "group1", nil,
			[]Destination{{Host: "host2.example.com", Port: 2222, User: "defaultuser", Name: "host2", Tags: []string{"tag1"}}},
			false,
		},
		{
			"target as a tag from inventory", "tag2", nil,
			[]Destination{{Host: "host3.example.com", Port: 22, User: "defaultuser", Name: "host3", Tags: []string{"tag1", "tag2"}}},
			false,
		},
		{
			"target as a tag matching multiple from inventory", "tag1", nil,
			[]Destination{
				{Name: "host2", Host: "host2.example.com", Port: 22, User: "defaultuser", Tags: []string{"tag1"}},
				{Name: "host3", Host: "host3.example.com", Port: 22, User: "defaultuser", Tags: []string{"tag1", "tag2"}}},
			false,
		},
		{
			"target as single host by name from inventory", "host3", nil,
			[]Destination{{Host: "host3.example.com", Port: 22, User: "defaultuser", Name: "host3", Tags: []string{"tag1", "tag2"}}},
			false,
		},
		{
			"target as single host from inventory", "host3.example.com", nil,
			[]Destination{{Host: "host3.example.com", Port: 22, User: "defaultuser", Name: "host3", Tags: []string{"tag1", "tag2"}}},
			false,
		},
		{
			"target as single host with port", "host4.example.com:2222", nil,
			[]Destination{{Host: "host4.example.com", Name: "host4.example.com", Port: 2222, User: "defaultuser"}},
			false,
		},
		{
			"target as single host address", "host2.example.com", nil,
			[]Destination{{Host: "host2.example.com", Port: 22, User: "defaultuser", Name: "host2", Tags: []string{"tag1"}}},
			false,
		},
		{
			"target as single host address with user", "user2@host5.example.com", nil,
			[]Destination{{Host: "host5.example.com", Name: "host5.example.com", Port: 22, User: "user2"}},
			false,
		},
		{
			"target as single host address, port and user", "user2@host5.example.com:2345", nil,
			[]Destination{{Host: "host5.example.com", Name: "host5.example.com", Port: 2345, User: "user2"}},
			false,
		},
		{"invalid host:port format", "host5.example.com:invalid", nil, nil, true},
		{"random host without a port", "host5.example.com", nil,
			[]Destination{{Host: "host5.example.com", Name: "host5.example.com", Port: 22, User: "defaultuser"}},
			false,
		},
		{
			"user override", "host3", &Overrides{User: "overriddenuser"},
			[]Destination{{Host: "host3.example.com", Port: 22, User: "overriddenuser", Name: "host3", Tags: []string{"tag1", "tag2"}}},
			false,
		},
		{
			"empty group direct targeting", "empty-group", nil,
			nil, // returns nil, no error
			false,
		},
		{
			"target with only empty groups", "target-empty", nil,
			nil,
			true, // should error when no hosts found
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			p.overrides = tc.overrides
			res, err := p.TargetHosts(tc.targetName)
			if tc.expectError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				require.Equal(t, tc.expected, res)
			}
		})
	}
}

func TestPlayBook_UpdateTasksTargets(t *testing.T) {
	tests := []struct {
		name     string
		playbook PlayBook
		vars     map[string]string
		expected PlayBook
	}{
		{
			name: "replace target variables",
			playbook: PlayBook{
				Tasks: []Task{{Targets: []string{"$target1", "target2"}}, {Targets: []string{"target3", "$target4"}}},
			},
			vars: map[string]string{"target1": "actualTarget1", "target4": "actualTarget4"},
			expected: PlayBook{
				Tasks: []Task{{Targets: []string{"actualTarget1", "target2"}}, {Targets: []string{"target3", "actualTarget4"}}},
			},
		},
		{
			name: "ignore single dollar sign",
			playbook: PlayBook{
				Tasks: []Task{{Targets: []string{"$"}}},
			},
			vars: map[string]string{"$": "actualTarget1"},
			expected: PlayBook{
				Tasks: []Task{{Targets: []string{"$"}}},
			},
		},
		{
			name: "ignore undefined variables",
			playbook: PlayBook{
				Tasks: []Task{{Targets: []string{"$undefined"}}},
			},
			vars: map[string]string{},
			expected: PlayBook{
				Tasks: []Task{{Targets: []string{}}},
			},
		},
		{
			name:     "playbook with no tasks",
			playbook: PlayBook{},
			vars: map[string]string{
				"target1": "actualTarget1",
			},
			expected: PlayBook{},
		},
		{
			name: "nil target variables",
			playbook: PlayBook{
				Tasks: []Task{{Targets: []string{"$target1", "target2"}}, {Targets: []string{"target3", "$target4"}}},
			},
			vars: nil,
			expected: PlayBook{
				Tasks: []Task{{Targets: []string{"target2"}}, {Targets: []string{"target3"}}},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.playbook.UpdateTasksTargets(tt.vars)
			assert.Equal(t, tt.expected, tt.playbook)
		})
	}
}

func TestPlayBook_loadInventory(t *testing.T) {
	// create temporary inventory files
	yamlData := []byte(`
groups:
  group1:
    - host: example.com
      port: 22
  group2:
    - host: another.com
hosts:
  - {host: one.example.com, port: 2222}
`)
	yamlFile, _ := os.CreateTemp("", "inventory-*.yaml")
	defer os.Remove(yamlFile.Name())
	_ = os.WriteFile(yamlFile.Name(), yamlData, 0o644)

	tomlData := []byte(`
[groups]
  group1 = [
    { host = "example.com", port = 22 },
  ]

  group2 = [
    { host = "another.com" },
  ]

[[hosts]]
  host = "one.example.com"
  port = 2222
`)
	tomlFile, _ := os.CreateTemp("", "inventory-*.toml")
	defer os.Remove(tomlFile.Name())
	_ = os.WriteFile(tomlFile.Name(), tomlData, 0o644)

	// create test HTTP server
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch filepath.Ext(r.URL.Path) {
		case ".bad":
			w.WriteHeader(http.StatusInternalServerError)
		case ".toml":
			http.ServeFile(w, r, tomlFile.Name())
		default:
			http.ServeFile(w, r, yamlFile.Name())
		}
	}))
	defer ts.Close()

	// create test cases
	testCases := []struct {
		name        string
		loc         string
		expectError bool
	}{
		{"load YAML from file", yamlFile.Name(), false},
		{"load YAML from URL", ts.URL + "/inventory.yaml", false},
		{"load YAML from URL without extension", ts.URL + "/inventory", false},
		{"load TOML from file", tomlFile.Name(), false},
		{"load TOML from URL", ts.URL + "/inventory.toml", false},
		{"load from URL with bad status", ts.URL + "/blah.bad", true},
		{"invalid URL", "http://not-a-valid-url", true},
		{"file not found", "nonexistent-file.yaml", true},
	}

	// run test cases
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			p := &PlayBook{User: "testuser"}
			inv, err := p.loadInventory(tc.loc)

			if tc.expectError {
				require.Error(t, err)
				return
			}

			require.NoError(t, err)
			assert.NotNil(t, inv)
			require.Len(t, inv.Groups, 3)
			require.Len(t, inv.Hosts, 1)

			allGroup := inv.Groups["all"]
			require.Len(t, allGroup, 3)
			assert.Equal(t, "another.com", allGroup[0].Host)
			assert.Equal(t, 22, allGroup[0].Port)
			assert.Equal(t, "example.com", allGroup[1].Host)
			assert.Equal(t, 22, allGroup[1].Port)
			assert.Equal(t, "one.example.com", allGroup[2].Host)
			assert.Equal(t, 2222, allGroup[2].Port)

			group1 := inv.Groups["group1"]
			require.Len(t, group1, 1)
			assert.Equal(t, "example.com", group1[0].Host)
			assert.Equal(t, 22, group1[0].Port)

			group2 := inv.Groups["group2"]
			require.Len(t, group2, 1)
			assert.Equal(t, "another.com", group2[0].Host)
			assert.Equal(t, 22, group2[0].Port)

			assert.Equal(t, "one.example.com", inv.Hosts[0].Host)
			assert.Equal(t, 2222, inv.Hosts[0].Port)
		})
	}
}

func TestPlayBook_loadInventoryWitAllGroup(t *testing.T) {
	// create temporary inventory files
	yamlData := []byte(`
groups:
  all:
    - host: example.com
      port: 22
  group2:
    - host: another.com
hosts:
  - {host: one.example.com, port: 2222}
`)

	yamlFile, _ := os.CreateTemp("", "inventory-*.yaml")
	defer os.Remove(yamlFile.Name())
	_ = os.WriteFile(yamlFile.Name(), yamlData, 0o644)

	p := &PlayBook{User: "testuser"}
	_, err := p.loadInventory(yamlFile.Name())
	require.EqualError(t, err, `group "all" is reserved for all hosts`)
}

func TestPlayBook_checkConfig(t *testing.T) {
	tbl := []struct {
		name        string
		playbook    PlayBook
		expectedErr string
	}{
		{
			name: "valid playbook",
			playbook: PlayBook{
				Tasks: []Task{
					{
						Name: "task1",
						Commands: []Cmd{
							{Script: "example_script"},
						},
					},
					{
						Name: "task2",
						Commands: []Cmd{
							{Delete: DeleteInternal{Location: "location"}},
						},
					},
				},
			},
			expectedErr: "",
		},
		{
			name: "empty task name",
			playbook: PlayBook{
				Tasks: []Task{
					{Name: ""},
				},
			},
			expectedErr: "task name is required",
		},

		{
			name: "invalid command",
			playbook: PlayBook{
				Tasks: []Task{
					{
						Name: "task1",
						Commands: []Cmd{
							{Name: "c1", Script: "example_script", Delete: DeleteInternal{Location: "location"}},
						},
					},
				},
			},
			expectedErr: `task "task1" rejected, invalid command "c1": only one of [script, delete] is allowed`,
		},
		{
			name: "duplicate task names",
			playbook: PlayBook{
				Tasks: []Task{
					{Name: "task1", Commands: []Cmd{{Script: "echo 1"}}},
					{Name: "task1", Commands: []Cmd{{Script: "echo 2"}}},
				},
			},
			expectedErr: `duplicate task name "task1"`,
		},
		{
			name: "duplicate task names case-insensitive",
			playbook: PlayBook{
				Tasks: []Task{
					{Name: "Deploy", Commands: []Cmd{{Script: "echo 1"}}},
					{Name: "deploy", Commands: []Cmd{{Script: "echo 2"}}},
				},
			},
			expectedErr: `duplicate task name "deploy"`,
		},
		{
			name: "duplicate task names unicode folding",
			playbook: PlayBook{Tasks: []Task{
				{Name: "Σ", Commands: []Cmd{{Script: "echo first"}}},
				{Name: "ς", Commands: []Cmd{{Script: "echo second"}}},
			}},
			expectedErr: `duplicate task name "ς"`,
		},
		{
			name: "distinct task names with same lowercase",
			playbook: PlayBook{Tasks: []Task{
				{Name: "İ", Commands: []Cmd{{Script: "echo first"}}},
				{Name: "i", Commands: []Cmd{{Script: "echo second"}}},
			}},
		},
		{
			name: "inline task before imported duplicate",
			playbook: PlayBook{Tasks: []Task{
				{Name: "deploy", Commands: []Cmd{{Script: "echo first"}}},
				{Name: "deploy", Commands: []Cmd{{Script: "echo second"}}, sourceFile: "tasks/deploy.yml"},
			}},
			expectedErr: `duplicate task name "deploy" (file: tasks/deploy.yml)`,
		},
		{
			name: "duplicate tasks from the same file",
			playbook: PlayBook{Tasks: []Task{
				{Name: "deploy", Commands: []Cmd{{Script: "echo first"}}, sourceFile: "tasks/deploy.yml"},
				{Name: "deploy", Commands: []Cmd{{Script: "echo second"}}, sourceFile: "tasks/deploy.yml"},
			}},
			expectedErr: `duplicate task name "deploy" (file: tasks/deploy.yml)`,
		},
		{
			name: "no commands",
			playbook: PlayBook{
				Tasks: []Task{
					{
						Name:     "task1",
						Commands: []Cmd{},
					},
				},
			},
			expectedErr: `task "task1" has no commands`,
		},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.playbook.checkConfig()
			if tt.expectedErr != "" {
				assert.EqualError(t, err, tt.expectedErr)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestPlayBook_loadSecrets(t *testing.T) {
	// mock secret provider
	secProvider := mocks.SecretsProviderMock{
		GetFunc: func(key string) (string, error) {
			if key == "secret1" {
				return "value1", nil
			}
			if key == "secret2" {
				return "value2", nil
			}
			return "", fmt.Errorf("unknown secret key %q", key)
		},
	}

	t.Run("successful secret loading", func(t *testing.T) {
		p := PlayBook{secretsProvider: &secProvider, Tasks: []Task{
			{Commands: []Cmd{{Options: CmdOptions{Secrets: []string{"secret1", "secret2"}}}}},
		}}
		err := p.loadSecrets()
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"secret1": "value1", "secret2": "value2"}, p.secrets)
	})

	t.Run("provider not set", func(t *testing.T) {
		p := PlayBook{Tasks: []Task{{Commands: []Cmd{{Options: CmdOptions{Secrets: []string{"secret1"}}}}}}}
		err := p.loadSecrets()
		require.Error(t, err)
		assert.Equal(t, "secrets are defined in playbook (1 secrets), but provider is not set", err.Error())
	})

	t.Run("provider retrieval failure", func(t *testing.T) {
		p := PlayBook{secretsProvider: &secProvider, Tasks: []Task{{Commands: []Cmd{{Options: CmdOptions{Secrets: []string{"unknown"}}}}}}}
		err := p.loadSecrets()
		require.Error(t, err)
		assert.Equal(t, "can't get secret \"unknown\" defined in task \"\", command \"\": unknown secret key \"unknown\"", err.Error())
	})
}

func TestPlayBook_AllTasks(t *testing.T) {
	p := PlayBook{Tasks: []Task{
		{Name: "task1", Targets: []string{"target1"}},
		{Name: "task2", Targets: []string{"target2", "target3"}},
	}}
	assert.Len(t, p.AllTasks(), 2)
	assert.Equal(t, "task1", p.AllTasks()[0].Name)
	assert.Equal(t, "task2", p.AllTasks()[1].Name)
	assert.Equal(t, []string{"target1"}, p.AllTasks()[0].Targets)
	assert.Equal(t, []string{"target2", "target3"}, p.AllTasks()[1].Targets)
}

func TestPlayBook_Import_Success(t *testing.T) {
	tbl := []struct {
		name      string
		file      string
		overrides *Overrides
		wantTasks []string
		check     func(t *testing.T, p *PlayBook)
	}{
		{"basic yaml", "testdata/import/main.yml", nil, []string{"install-deps", "setup-user", "deploy-app"},
			func(t *testing.T, p *PlayBook) {
				assert.Equal(t, "restart", p.Tasks[2].Commands[1].Name)
				assert.Equal(t, "docker pull app:latest", p.Tasks[2].Commands[0].Script)
			}},
		{"basic toml", "testdata/import/main.toml", nil, []string{"install-deps", "setup-user", "deploy-app"}, nil},
		{"mixed with inline", "testdata/import/mixed.yml", nil, []string{"install-deps", "setup-user", "inline-task", "deploy-app"},
			func(t *testing.T, p *PlayBook) {
				assert.Equal(t, "restart", p.Tasks[3].Commands[1].Name)
			}},
		{"multi file", "testdata/import/multi-import.yml", nil, []string{"install-deps", "setup-user", "check-task", "final-check"}, nil},
		{"cross format", "testdata/import/cross-format.yml", nil, []string{"from-toml", "inline-after-toml"}, nil},
		{"with adhoc override", "testdata/import/main.yml", &Overrides{AdHocCommand: "echo test"}, []string{"install-deps", "setup-user", "deploy-app"}, nil},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			p, err := New(tt.file, tt.overrides, nil)
			require.NoError(t, err)
			require.Len(t, p.Tasks, len(tt.wantTasks))
			for i, name := range tt.wantTasks {
				assert.Equal(t, name, p.Tasks[i].Name)
			}
			if tt.check != nil {
				tt.check(t, p)
			}
		})
	}
}

func TestPlayBook_Import_Error(t *testing.T) {
	tbl := []struct {
		name string
		file string
		want []string
	}{
		{"nested rejected", "testdata/import/nested-import.yml", []string{"contains nested import of"}},
		{"missing file", "testdata/import/missing-import.yml", []string{"can't read import", "tasks/nonexistent.yml"}},
		{"empty tasks", "testdata/import/empty-import.yml", []string{"has no tasks"}},
		{"empty yaml file", "testdata/import/empty-yaml-import.yml", []string{"tasks/empty-file.yml has no tasks"}},
		{"invalid content", "testdata/import/bad-format-import.yml", []string{"can't parse import file"}},
		{"unknown format", "testdata/import/unknown-format.yml", []string{"unknown format for import file"}},
		{"dup task name in file", "testdata/import/dup-task-import.yml", []string{"import file", `duplicate task name "dup-task"`}},
		{"cross file dup", "testdata/import/cross-file-dup.yml", []string{"duplicate task name", "shared-task", "tasks/a.yml", "tasks/b.yml"}},
		{"inline collision", "testdata/import/collision-inline.yml", []string{`duplicate task name "install-deps"`, "tasks/prepare.yml"}},
		{"entry with extra fields", "testdata/import/import-with-name.yml", []string{"must not include other task fields"}},
		{"entry with commands", "testdata/import/import-with-commands.yml", []string{"must not include other task fields"}},
		{"entry with targets", "testdata/import/import-with-targets.yml", []string{"must not include other task fields"}},
		{"entry with sudo", "testdata/import/import-with-sudo.yml", []string{"must not include other task fields"}},
		{"absolute path rejected", "testdata/import/absolute-path.yml", []string{"must be relative"}},
		{"toml unknown fields", "testdata/import/toml-unknown-fields.yml", []string{"can't parse import file"}},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			_, err := New(tt.file, nil, nil)
			require.Error(t, err)
			for _, substr := range tt.want {
				require.ErrorContains(t, err, substr)
			}
		})
	}
}

func TestPlayBook_checkConfigSSHTempDir(t *testing.T) {
	tbl := []struct {
		dir   string
		valid bool
	}{
		{"", true},
		{"/tmp", true},
		{"/", true},
		{"/var/tmp/spot-1.2_x+y@z:0", true},
		{"/srv/отчёты", true},
		{"/tmp/Deploy Staging", false},
		{"/tmp/backup[prod]", false},
		{"$HOME/tmp", false},
		{"/home/$USER/tmp", false},
		{"~/tmp", false},
		{"tmp", false},
		{"-foo", false},
		{"a=b/tmp", false},
		{"/tmp/a;b", false},
		{"/tmp/a&b", false},
		{"/tmp/a'b", false},
		{"/tmp/(a)", false},
		{"/tmp/st*r", false},
		{"/tmp/`id`", false},
		{`/tmp/a\b`, false},
		{"/tmp/a\n", false},
	}
	for _, tt := range tbl {
		t.Run(tt.dir, func(t *testing.T) {
			tasks := []Task{{Name: "task1", Commands: []Cmd{{Script: "echo 1"}}}}
			for _, pb := range []PlayBook{
				{SSHTempDir: tt.dir, Tasks: tasks},
				{overrides: &Overrides{SSHTempDir: tt.dir}, Tasks: tasks},
			} {
				err := pb.checkConfig()
				if tt.valid {
					require.NoError(t, err)
					continue
				}
				require.ErrorContains(t, err, fmt.Sprintf("ssh_temp %q", tt.dir))
			}
		})
	}
}

func TestNew_RejectsUnusableSSHTempDir(t *testing.T) {
	tbl := []struct{ name, file, body string }{
		{"full yaml", "spot.yml", "ssh_temp: ~/tmp\ntasks: [{name: t1, commands: [{script: echo 1}]}]\n"},
		{"simple yaml", "spot.yml", "ssh_temp: ~/tmp\ntargets: [h1]\ntask: [{script: echo 1}]\n"},
		{"simple toml", "spot.toml", "ssh_temp = '~/tmp'\ntargets = ['h1']\n[[task]]\nscript = 'echo 1'\n"},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			fname := filepath.Join(t.TempDir(), tt.file)
			require.NoError(t, os.WriteFile(fname, []byte(tt.body), 0o600))
			_, err := New(fname, nil, nil)
			require.ErrorContains(t, err, `ssh_temp "~/tmp"`)
		})
	}
}

func TestNew_SecretsFile(t *testing.T) {
	load := func(t *testing.T, file, body string) (*PlayBook, *mocks.SecretsProviderMock, error) {
		t.Helper()
		provider := &mocks.SecretsProviderMock{GetFunc: func(string) (string, error) { return "val", nil }}
		fname := filepath.Join(t.TempDir(), file)
		require.NoError(t, os.WriteFile(fname, []byte(body), 0o600))
		pbook, err := New(fname, nil, provider)
		return pbook, provider, err
	}
	want := &SecretsFileInternal{Dest: "/srv/app/.env", Vars: []SecretsFileVar{{Name: "A", Key: "app/a"}, {Name: "B", Key: "app/b", Field: "id"}}}

	valid := []struct{ name, file, body string }{
		{"full yaml", "spot.yml", "tasks: [{name: t1, commands: [{name: c1, secrets_file: {dst: /srv/app/.env, " +
			"vars: [{name: A, key: app/a}, {name: B, key: app/b, field: id}]}}]}]\n"},
		{"simple yaml", "spot.yml", "targets: [h1]\ntask: [{name: c1, secrets_file: {dst: /srv/app/.env, " +
			"vars: [{name: A, key: app/a}, {name: B, key: app/b, field: id}]}}]\n"},
		{"full toml", "spot.toml", "[[tasks]]\nname = 't1'\n[[tasks.commands]]\nname = 'c1'\n[tasks.commands.secrets_file]\n" +
			"dst = '/srv/app/.env'\nvars = [{name = 'A', key = 'app/a'}, {name = 'B', key = 'app/b', field = 'id'}]\n"},
		{"simple toml", "spot.toml", "targets = ['h1']\n[[task]]\nname = 'c1'\n[task.secrets_file]\n" +
			"dst = '/srv/app/.env'\nvars = [{name = 'A', key = 'app/a'}, {name = 'B', key = 'app/b', field = 'id'}]\n"},
	}
	for _, tt := range valid {
		t.Run(tt.name, func(t *testing.T) {
			pbook, provider, err := load(t, tt.file, tt.body)
			require.NoError(t, err)
			assert.Equal(t, want, pbook.Tasks[0].Commands[0].SecretsFile)
			assert.Empty(t, provider.GetCalls(), "nothing read on load")

			tsk, err := pbook.Task(pbook.Tasks[0].Name)
			require.NoError(t, err)
			assert.Equal(t, want, tsk.Commands[0].SecretsFile)
		})
	}

	formats := []struct{ name, file, body, want string }{
		{"yaml format", "spot.yml", "format: shell, ", "shell"},
		{"bare yaml format", "spot.yml", "format: , ", ""},
		{"empty yaml format", "spot.yml", "format: '', ", ""},
		{"toml format", "spot.toml", "format = 'compose'\n", "compose"},
		{"empty toml format", "spot.toml", "format = ''\n", ""},
	}
	for _, tt := range formats {
		t.Run(tt.name, func(t *testing.T) {
			body := "tasks: [{name: t1, commands: [{name: c1, secrets_file: {dst: /f, " + tt.body + "vars: [{name: A, key: k}]}}]}]\n"
			if tt.file == "spot.toml" {
				body = "[[tasks]]\nname = 't1'\n[[tasks.commands]]\nname = 'c1'\n[tasks.commands.secrets_file]\ndst = '/f'\n" +
					tt.body + "vars = [{name = 'A', key = 'k'}]\n"
			}
			pbook, _, err := load(t, tt.file, body)
			require.NoError(t, err)
			assert.Equal(t, tt.want, pbook.Tasks[0].Commands[0].SecretsFile.Format)
		})
	}

	const cmd = "secrets_file: {dst: /f, vars: [{name: A, key: k}]}"
	const badOpts = `invalid command "c1": secrets_file doesn't support local and sudo options`
	invalid := []struct{ name, file, body, err string }{
		{"bare block", "spot.yml", "tasks: [{name: t1, commands: [{name: c1, secrets_file: }]}]\n", "is not a clean absolute path"},
		{"empty block", "spot.yml", "tasks: [{name: t1, commands: [{name: c1, secrets_file: {}}]}]\n", "is not a clean absolute path"},
		{"empty toml table", "spot.toml", "[[tasks]]\nname = 't1'\n[[tasks.commands]]\nname = 'c1'\n[tasks.commands.secrets_file]\n",
			"is not a clean absolute path"},
		{"bare block with script", "spot.yml", "tasks: [{name: t1, commands: [{name: c1, script: ls, secrets_file: }]}]\n",
			"only one of [script, secrets_file] is allowed"},
		{"empty block with script", "spot.yml", "tasks: [{name: t1, commands: [{name: c1, script: ls, secrets_file: {}}]}]\n",
			"only one of [script, secrets_file] is allowed"},
		{"empty toml table with script", "spot.toml",
			"[[tasks]]\nname = 't1'\n[[tasks.commands]]\nname = 'c1'\nscript = 'ls'\n[tasks.commands.secrets_file]\n",
			"only one of [script, secrets_file] is allowed"},
		{"unknown yaml format", "spot.yml",
			"tasks: [{name: t1, commands: [{name: c1, secrets_file: {dst: /f, format: env, vars: [{name: A, key: k}]}}]}]\n",
			`secrets_file format "env" is invalid`},
		{"unknown toml format", "spot.toml", "[[tasks]]\nname = 't1'\n[[tasks.commands]]\nname = 'c1'\n[tasks.commands.secrets_file]\n" +
			"dst = '/f'\nformat = 'env'\nvars = [{name = 'A', key = 'k'}]\n", `secrets_file format "env" is invalid`},
		{"local", "spot.yml", "tasks: [{name: t1, commands: [{name: c1, " + cmd + ", options: {local: true, secrets: [k]}}]}]\n", badOpts},
		{"sudo", "spot.yml", "tasks: [{name: t1, commands: [{name: c1, " + cmd + ", options: {sudo: true, secrets: [k]}}]}]\n", badOpts},
		{"local from task", "spot.yml",
			"tasks: [{name: t1, options: {local: true, secrets: [k]}, commands: [{name: c1, " + cmd + "}]}]\n", badOpts},
		{"sudo from task", "spot.yml",
			"tasks: [{name: t1, options: {sudo: true, secrets: [k]}, commands: [{name: c1, " + cmd + "}]}]\n", badOpts},
		{"sudo in simple playbook", "spot.yml", "targets: [h1]\noptions: {sudo: true}\ntask: [{name: c1, " + cmd + "}]\n", badOpts},
	}
	for _, tt := range invalid {
		t.Run(tt.name, func(t *testing.T) {
			_, provider, err := load(t, tt.file, tt.body)
			require.ErrorContains(t, err, tt.err)
			assert.Empty(t, provider.GetCalls(), "rejected before secrets load")
		})
	}
}

func TestPlayBook_Secret(t *testing.T) {
	fname := filepath.Join(t.TempDir(), "spot.yml")
	require.NoError(t, os.WriteFile(fname, []byte("tasks: [{name: t1, commands: [{script: echo 1}]}]\n"), 0o600))

	t.Run("read once and not a part of all values", func(t *testing.T) {
		provider := &mocks.SecretsProviderMock{GetFunc: func(key string) (string, error) { return "val-" + key, nil }}
		pbook, err := New(fname, nil, provider)
		require.NoError(t, err)
		for range 3 {
			val, e := pbook.Secret("k1")
			require.NoError(t, e)
			assert.Equal(t, "val-k1", val)
		}
		assert.Len(t, provider.GetCalls(), 1)
		assert.Empty(t, pbook.AllSecretValues())
	})

	t.Run("ad-hoc playbook", func(t *testing.T) {
		provider := &mocks.SecretsProviderMock{GetFunc: func(string) (string, error) { return "val", nil }}
		pbook, err := New("", &Overrides{AdHocCommand: "ls"}, provider)
		require.NoError(t, err)
		val, err := pbook.Secret("k1")
		require.NoError(t, err)
		assert.Equal(t, "val", val)
	})

	t.Run("no provider", func(t *testing.T) {
		pbook, err := New(fname, nil, nil)
		require.NoError(t, err)
		_, err = pbook.Secret("k1")
		require.EqualError(t, err, "secrets provider is not set")
	})

	t.Run("made without New", func(t *testing.T) {
		_, err := (&PlayBook{}).Secret("k1")
		require.EqualError(t, err, "secrets provider is not set")
	})
}

func TestPlayBook_SSHTempDir(t *testing.T) {
	tests := []struct {
		name        string
		playbookFn  string
		overrideDir string
		want        string
	}{
		{
			name:        "default temp dir",
			playbookFn:  "testdata/f1.yml",
			overrideDir: "",
			want:        "/tmp",
		},
		{
			name:        "temp dir from playbook",
			playbookFn:  "testdata/with-ssh-config.yml",
			overrideDir: "",
			want:        "/tmp/spot",
		},
		{
			name:        "temp dir from override",
			playbookFn:  "testdata/with-ssh-config.yml",
			overrideDir: "/custom/temp",
			want:        "/custom/temp",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			overrides := &Overrides{SSHTempDir: tt.overrideDir}
			pbook, err := New(tt.playbookFn, overrides, &secrets.NoOpProvider{})
			require.NoError(t, err)
			assert.Equal(t, tt.want, pbook.sshTempDir())

			// verify each command gets correct temp dir set
			if pbook.Tasks != nil {
				for _, tsk := range pbook.Tasks {
					for _, cmd := range tsk.Commands {
						assert.Equal(t, tt.want, cmd.SSHTempDir, "task %q command %q", tsk.Name, cmd.Name)
					}
				}
			}
		})
	}
}

func TestPlayBook_AllSecretValuesEscapedForms(t *testing.T) {
	p := &PlayBook{secrets: map[string]string{"A": "plain", "B": `p$w"d`, "C": "", "D": "\n"}}
	assert.Subset(t, p.AllSecretValues(), []string{`p$w"d`, `p\$w\"d`, `p\\$w\\\"d`, "plain"})
	assert.NotContains(t, p.AllSecretValues(), "")

	tbl := []struct{ name, secret, printed string }{
		{name: "sudo password with an apostrophe", secret: `pa'ss`, printed: `pa'\''ss`},
		{name: "sudo password with a backslash", secret: `pa\ss`, printed: `pa'\\'ss`},
		{name: "sudo password in the quoted debug line", secret: `pa'ss`, printed: `pa'\\''ss`},
		{name: "sed replacement", secret: `a&b|c`, printed: `a'\\'&b'\\'|c`},
		{name: "multiline value in the quoted debug line", secret: "line1\nline2", printed: `line1\nline2`},
		{name: "tab in the quoted debug line", secret: "a\tb", printed: `a\tb`},
		{name: "final newline dropped by the shell", secret: "line1\nline2\n", printed: "line1\nline2"},
		{name: "lines joined by an unquoted echo", secret: "line1\n\tline2\n", printed: "line1 line2"},
		{name: "joined lines keep a carriage return", secret: "line1\r\nline2\r\n", printed: "line1\r line2\r"},
		{name: "joined lines captured as a variable", secret: "line1\r\nline2\r\n", printed: "line1\r line2"},
		{name: "joined lines in double quotes", secret: "a$b\nline2", printed: `a\$b line2`},
		{name: "exported in a single-line command", secret: `p'a$s"s`, printed: `p'\''a'\\'$s'\\'"s`},
		{name: "exported in the quoted debug line", secret: `p$s`, printed: `p'\\\\'$s`},
		{name: "passed on as a variable in a single-line command", secret: `p'a$s"s`, printed: `p'\''a$s'\\'"s`},
		{name: "passed on as a variable in the quoted debug line", secret: `p$s"s`, printed: `p$s'\\\\'\"s`},
		{name: "captured in single quotes", secret: "p$a`s", printed: "p\\$a`s"},
		{name: "captured in single quotes and used in another value", secret: "p$a\"`s", printed: "p\\$a\\\"`s"},
		{name: "lines joined by the echo report", secret: "line1\r\n\nline2\n", printed: "line1; line2"},
		{name: "final newline kept", secret: "line1\nline2\n", printed: "line1\nline2\n"},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			p := &PlayBook{secrets: map[string]string{"A": tt.secret}}
			assert.Contains(t, p.AllSecretValues(), tt.printed)
		})
	}
}
