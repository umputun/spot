package testport

import (
	"net"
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
