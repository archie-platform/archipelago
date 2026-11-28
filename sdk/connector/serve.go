package connector

import (
	"context"
	"fmt"
	"os"

	goplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"

	connectorv1 "github.com/archie-platform/archipelago/sdk/connector/v1"
	"github.com/archie-platform/archipelago/sdk/remote"
)

const surface = "connector"

type plugin struct {
	goplugin.NetRPCUnsupportedPlugin
	impl connectorv1.ConnectorServiceServer
}

func (p *plugin) GRPCServer(_ *goplugin.GRPCBroker, s *grpc.Server) error {
	connectorv1.RegisterConnectorServiceServer(s, p.impl)
	return nil
}

func (*plugin) GRPCClient(context.Context, *goplugin.GRPCBroker, *grpc.ClientConn) (any, error) {
	return nil, nil
}

// Serve runs the connector build returns as the extension process, either as a
// standalone remote gRPC server when ARCHIE_EXTENSION_LISTEN is set or as a
// go-plugin subprocess.
func Serve(build func(Config) (Connector, error)) {
	impl := &server{build: build}
	if handled, err := remote.Serve(func(s *grpc.Server) {
		connectorv1.RegisterConnectorServiceServer(s, impl)
	}); handled {
		if err != nil {
			fmt.Fprintln(os.Stderr, "connector:", err)
			os.Exit(1)
		}
		return
	}
	goplugin.Serve(&goplugin.ServeConfig{
		HandshakeConfig: goplugin.HandshakeConfig{
			ProtocolVersion:  1,
			MagicCookieKey:   "ARCHIE_EXTENSION",
			MagicCookieValue: "archie",
		},
		Plugins:    goplugin.PluginSet{surface: &plugin{impl: impl}},
		GRPCServer: goplugin.DefaultGRPCServer,
	})
}
