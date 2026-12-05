// Package testport picks host ports for test containers.
package testport

import (
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"net"
	"strconv"
	"syscall"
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
		// the range sits below the ephemeral ports of the mac (49152+), the Docker Desktop vm (55000+)
		// and linux (32768+), which their outgoing connections take without a listen check seeing them.
		hostPort, err := freePort(20000, 32767, 20)
		if err != nil {
			t.Fatalf("can't find a free port: %v", err)
		}
		if hc.PortBindings == nil {
			hc.PortBindings = network.PortMap{}
		}
		hc.PortBindings[port] = []network.PortBinding{{HostPort: strconv.Itoa(hostPort)}}
	}
}

// freePort returns a random port in [lo, hi] that can be listened on, trying up to attempts picks.
func freePort(lo, hi, attempts int) (int, error) {
	for range attempts {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(hi-lo+1)))
		if err != nil {
			return 0, fmt.Errorf("can't pick a random port: %w", err)
		}
		port := lo + int(n.Int64())
		ln, err := net.Listen("tcp", ":"+strconv.Itoa(port)) //nolint:gosec // docker publishes on all interfaces too
		if errors.Is(err, syscall.EADDRINUSE) {
			continue
		}
		if err != nil {
			return 0, fmt.Errorf("can't listen on port %d: %w", port, err)
		}
		if err := ln.Close(); err != nil {
			return 0, fmt.Errorf("can't release port %d: %w", port, err)
		}
		return port, nil
	}
	return 0, fmt.Errorf("no free port in %d-%d after %d attempts", lo, hi, attempts)
}
