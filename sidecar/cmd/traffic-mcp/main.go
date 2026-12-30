// Command traffic-mcp is the decoupled traffic & replay MCP sidecar for com.xsec.workspace.traffic.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/xsec-labs/xsec-plugin-traffic/sidecar/internal/mcpsdk"
	"github.com/xsec-labs/xsec-plugin-traffic/sidecar/internal/server"
	"github.com/xsec-labs/xsec-plugin-traffic/sidecar/internal/store"
	"github.com/xsec-labs/xsec-plugins/sdk/go/hostsdk"
)

const pluginDataEnv = "PLUGIN_DATA"

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	dataDir, err := pluginDataDir()
	if err != nil {
		return err
	}
	var hostClient *hostsdk.Client
	if endpoint, ok := hostsdk.EndpointFromEnv(); ok && endpoint != "" {
		hostClient, err = hostsdk.New(endpoint, server.HostTimeout)
		if err != nil {
			return err
		}
	}
	ctx := context.Background()
	st, err := store.Open(ctx, dataDir)
	if err != nil {
		return err
	}
	defer st.Close()
	srv, err := server.New(server.Options{Store: st, Host: hostClient})
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "traffic_mcp.started mode=%s\n", srv.ModeName())
	return srv.Run(ctx, &mcpsdk.StdioTransport{})
}

func pluginDataDir() (string, error) {
	v, ok := os.LookupEnv(pluginDataEnv)
	if !ok || v == "" {
		return "", errors.New("PLUGIN_DATA is required for traffic-mcp")
	}
	return v, nil
}
