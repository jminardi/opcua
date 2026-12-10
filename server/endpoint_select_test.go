// Copyright 2018-2026 opcua authors. All rights reserved.
// Use of this source code is governed by a MIT-style license that can be
// found in the LICENSE file.

package server

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/gopcua/opcua"
	"github.com/gopcua/opcua/ua"
)

// endpointServer returns a server that is not started, with the endpoint list
// a started server builds for hosts and two security configurations. It holds
// the configuration only, because the selection reads nothing else.
func endpointServer(hosts ...string) *Server {
	opts := []Option{
		EnableSecurity("None", ua.MessageSecurityModeNone),
		EnableSecurity("Basic256Sha256", ua.MessageSecurityModeSignAndEncrypt),
		EnableAuthMode(ua.UserTokenTypeAnonymous),
	}
	for _, h := range hosts {
		opts = append(opts, EndPoint(h, 4840))
	}
	cfg := &serverConfig{}
	for _, opt := range opts {
		opt(cfg)
	}
	s := &Server{cfg: cfg}
	s.initEndpoints()
	return s
}

// TestEndpointsFor checks which endpoints a client is offered for the URL it
// names in GetEndpoints and CreateSession. Part 4, 5.5.4 says of the
// endpointUrl parameter of GetEndpoints: "The Server uses this information
// for diagnostics and to determine what URLs to return in the response. The
// Server should return a suitable default URL if it does not recognize the
// HostName in the URL."
func TestEndpointsFor(t *testing.T) {
	const (
		hostA     = "opc.tcp://a.example:4840"
		hostB     = "opc.tcp://b.example:4840"
		unknown   = "opc.tcp://192.0.2.7:4840"
		bothModes = 2
	)

	tests := []struct {
		name       string
		hosts      []string
		requestURL string
		wantURLs   []string
	}{
		{
			name:       "a configured URL is offered as configured",
			hosts:      []string{"a.example", "b.example"},
			requestURL: hostB,
			wantURLs:   []string{hostB},
		},
		{
			name:       "case and a trailing slash do not prevent a match",
			hosts:      []string{"a.example", "b.example"},
			requestURL: "opc.tcp://B.Example:4840/",
			wantURLs:   []string{hostB},
		},
		{
			name:       "an unconfigured URL is offered back to the client",
			hosts:      []string{"0.0.0.0", "a.example"},
			requestURL: unknown,
			wantURLs:   []string{unknown},
		},
		{
			name:       "a server configured with a bind address only still answers",
			hosts:      []string{"0.0.0.0"},
			requestURL: unknown,
			wantURLs:   []string{unknown},
		},
		{
			name:       "a request without a URL is not offered a bind address",
			hosts:      []string{"0.0.0.0", "a.example"},
			requestURL: "",
			wantURLs:   []string{hostA},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := endpointServer(tt.hosts...)

			eps := s.endpointsFor(tt.requestURL)

			// One endpoint for each enabled security configuration,
			// never one for each configured host.
			require.Len(t, eps, bothModes)
			modes := make(map[ua.MessageSecurityMode]bool)
			var urls []string
			for _, ep := range eps {
				modes[ep.SecurityMode] = true
				urls = append(urls, ep.EndpointURL)
			}
			require.Len(t, modes, bothModes, "each security configuration once")
			for _, u := range urls {
				require.Contains(t, tt.wantURLs, u)
			}
		})
	}

	t.Run("the configured endpoints are not modified", func(t *testing.T) {
		s := endpointServer("0.0.0.0", "a.example")
		s.endpointsFor(unknown)
		for _, ep := range s.Endpoints() {
			require.NotEqual(t, unknown, ep.EndpointURL)
		}
	})
}

// TestClientConnectsByUnconfiguredAddress starts a server that listens on
// every interface and advertises a host name the client does not use. A
// client that dials the loopback address is offered an endpoint with that
// address and opens a session through it.
func TestClientConnectsByUnconfiguredAddress(t *testing.T) {
	port := freePort(t)
	srv := New(
		EndPoint("0.0.0.0", port),
		EndPoint("advertised.invalid", port),
		EnableSecurity("None", ua.MessageSecurityModeNone),
		EnableAuthMode(ua.UserTokenTypeAnonymous),
	)
	require.NoError(t, srv.Start(context.Background()))
	t.Cleanup(func() { srv.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	addr := fmt.Sprintf("opc.tcp://127.0.0.1:%d", port)

	eps, err := opcua.GetEndpoints(ctx, addr)
	require.NoError(t, err)
	require.Len(t, eps, 1)
	require.Equal(t, addr, eps[0].EndpointURL)

	c, err := opcua.NewClient(addr, opcua.SecurityFromEndpoint(eps[0], ua.UserTokenTypeAnonymous))
	require.NoError(t, err)
	require.NoError(t, c.Connect(ctx))
	defer c.Close(ctx)

	// The session answers the same question the discovery call asked.
	resp, err := c.GetEndpoints(ctx)
	require.NoError(t, err)
	require.Len(t, resp.Endpoints, 1)
	require.Equal(t, addr, resp.Endpoints[0].EndpointURL)
}
