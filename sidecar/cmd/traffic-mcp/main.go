// Command traffic-mcp is the MCP server of com.xsec.workspace.traffic. Desktop starts it.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/xsec-labs/xsec-plugin-traffic/sidecar/internal/mcpsdk"
	"github.com/xsec-labs/xsec-plugin-traffic/sidecar/internal/server"
	"github.com/xsec-labs/xsec-plugins/sdk/go/hostsdk"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	endpoint, ok := hostsdk.EndpointFromEnv()
	if !ok {
		return errors.New(hostsdk.EndpointEnv + " is not set; XSEC Desktop starts this program")
	}
	host, err := hostsdk.New(endpoint, server.HostTimeout)
	if err != nil {
		return err
	}
	srv, err := server.New(host)
	if err != nil {
		return err
	}
	return srv.Run(context.Background(), &mcpsdk.StdioTransport{})
}
