//go:build darwin && arm64

package mac

import (
	"context"
	"io"

	"github.com/containers/gvisor-tap-vsock/pkg/transport"
	"github.com/containers/gvisor-tap-vsock/pkg/types"
	"github.com/containers/gvisor-tap-vsock/pkg/virtualnetwork"
	"github.com/sirupsen/logrus"
)

// The network card of the machine. What the machine itself knows of its network is in the script
// that prepares it.
const address = "5a:94:ef:e4:0c:ee"

// connect makes the network of a machine: this program opens each connection that comes out of it.
func connect(ctx context.Context, socket string) error {
	logrus.SetOutput(io.Discard) // it notes each connection that fails, which the machine learns anyway
	network, err := virtualnetwork.New(&types.Configuration{
		MTU: 1500, Subnet: "192.168.127.0/24", GatewayIP: "192.168.127.1", GatewayMacAddress: "5a:94:ef:e4:0c:dd",
	})
	if err != nil {
		return err
	}
	conn, err := transport.ListenUnixgram("unixgram://" + socket)
	if err != nil {
		return err
	}
	go func() {
		<-ctx.Done()
		conn.Close()
	}()
	go func() {
		// Without vfkit there is no machine, and its end is noticed elsewhere.
		if card, err := transport.AcceptVfkit(conn); err == nil {
			_ = network.AcceptVfkit(ctx, card)
		}
	}()
	return nil
}
