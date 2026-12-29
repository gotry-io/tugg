//go:build darwin && arm64

package mac

import (
	"context"

	"github.com/containers/gvisor-tap-vsock/pkg/transport"

	"github.com/gotry-io/tugg/internal/virtual/network"
)

// connect makes the network of a machine. What the machine itself knows of it is in the script that prepares
// it.
func connect(ctx context.Context, socket string) error {
	n, err := network.New(false)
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
			_ = n.Serve(ctx, card)
		}
	}()
	return nil
}
