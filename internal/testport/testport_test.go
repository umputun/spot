package testport

import (
	"fmt"
	"net"
	"strconv"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBind(t *testing.T) {
	sshPort, otherPort := network.MustParsePort("2222/tcp"), network.MustParsePort("80/tcp")

	t.Run("binds the container port to a free host port", func(t *testing.T) {
		hc := container.HostConfig{}
		Bind(t, "2222/tcp")(&hc)
		require.Len(t, hc.PortBindings[sshPort], 1)
		hostPort := hc.PortBindings[sshPort][0].HostPort
		assert.NotEqual(t, "0", hostPort)
		port, err := strconv.Atoi(hostPort)
		require.NoError(t, err)
		assert.GreaterOrEqual(t, port, 20000)
		assert.LessOrEqual(t, port, 32767)
		ln, err := net.Listen("tcp", ":"+hostPort)
		require.NoError(t, err)
		require.NoError(t, ln.Close())
	})

	t.Run("picks the port on each call", func(t *testing.T) {
		hc := container.HostConfig{}
		modifier := Bind(t, "2222/tcp")
		modifier(&hc)
		ln, err := net.Listen("tcp", ":"+hc.PortBindings[sshPort][0].HostPort)
		require.NoError(t, err)
		defer ln.Close()
		taken := hc.PortBindings[sshPort][0].HostPort
		modifier(&hc)
		require.Len(t, hc.PortBindings[sshPort], 1)
		assert.NotEqual(t, taken, hc.PortBindings[sshPort][0].HostPort)
	})

	t.Run("keeps other bindings", func(t *testing.T) {
		other := []network.PortBinding{{HostPort: "8080"}}
		hc := container.HostConfig{PortBindings: network.PortMap{otherPort: other}}
		Bind(t, "2222/tcp")(&hc)
		assert.Equal(t, other, hc.PortBindings[otherPort])
		assert.Len(t, hc.PortBindings[sshPort], 1)
	})
}

func TestFreePort(t *testing.T) {
	t.Run("fails when every pick is taken", func(t *testing.T) {
		held, err := net.Listen("tcp", ":0")
		require.NoError(t, err)
		defer held.Close()
		port := held.Addr().(*net.TCPAddr).Port
		_, err = freePort(port, port, 3)
		require.EqualError(t, err, fmt.Sprintf("no free port in %d-%d after 3 attempts", port, port))
	})

	t.Run("returns a listen error other than a taken port", func(t *testing.T) {
		_, err := freePort(70000, 70000, 3)
		require.ErrorContains(t, err, "can't listen on port 70000")
	})

	t.Run("retries past a taken port", func(t *testing.T) {
		var free int
		var held net.Listener
		for range 20 {
			port, err := freePort(20000, 32766, 20)
			require.NoError(t, err)
			if held, err = net.Listen("tcp", ":"+strconv.Itoa(port+1)); err == nil {
				free = port
				break
			}
		}
		require.NotNil(t, held)
		defer held.Close()
		for range 32 {
			port, err := freePort(free, free+1, 64)
			require.NoError(t, err)
			require.Equal(t, free, port)
		}
	})
}
