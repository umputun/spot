// Package testport picks host ports for test containers.
package testport

import (
	"net"
	"strconv"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
)

// Bind returns a testcontainers HostConfigModifier publishing containerPort on a free host port.
// A port taken before docker binds it is not published.
func Bind(t testing.TB, containerPort string) func(*container.HostConfig) {
	t.Helper()
	port, err := network.ParsePort(containerPort)
	if err != nil {
		t.Fatalf("invalid container port %q: %v", containerPort, err)
	}

	return func(hc *container.HostConfig) {
		t.Helper()
		// testcontainers asks docker for host port "0". Docker Desktop picks the number inside its vm,
		// which doesn't see the ports taken on the host, and silently drops one it can't bind.
		// the modifier runs right before the container is created, after the image pull.
		ln, err := net.Listen("tcp", ":0") //nolint:gosec // docker publishes on all interfaces too
		if err != nil {
			t.Fatalf("can't find a free port: %v", err)
		}
		hostPort := ln.Addr().(*net.TCPAddr).Port
		if err := ln.Close(); err != nil {
			t.Fatalf("can't release port %d: %v", hostPort, err)
		}
		if hc.PortBindings == nil {
			hc.PortBindings = network.PortMap{}
		}
		hc.PortBindings[port] = []network.PortBinding{{HostPort: strconv.Itoa(hostPort)}}
	}
}
