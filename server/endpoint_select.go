// Copyright 2018-2026 opcua authors. All rights reserved.
// Use of this source code is governed by a MIT-style license that can be
// found in the LICENSE file.

package server

import (
	"net/url"
	"strings"

	"github.com/gopcua/opcua/ua"
)

// endpointsFor returns the endpoints to describe to a client that reached the
// server through requestURL. GetEndpoints and CreateSession both use it, so a
// client that compares the two lists finds them equal.
//
// Endpoints whose URL matches requestURL are preferred. When none matches,
// the client reached the server by an address the configuration does not
// name: an IP address instead of the host name, a short name, or an address
// behind NAT. An empty list would leave that client with nothing to connect
// to, so the server returns one endpoint for each enabled security policy and
// mode, with the URL the client used. That URL is the one address known to
// reach the server from where the client is.
//
// A request without a URL gets the configured URLs, except those on an
// unspecified address (0.0.0.0, ::). Such a URL names the interfaces the
// server listens on, and a client cannot connect to it.
func (s *Server) endpointsFor(requestURL string) []*ua.EndpointDescription {
	all := s.Endpoints()

	want := normalizeEndpointURL(requestURL)
	matching := make([]*ua.EndpointDescription, 0, len(all))
	for _, ep := range all {
		if normalizeEndpointURL(ep.EndpointURL) == want {
			matching = append(matching, ep)
		}
	}
	if len(matching) > 0 {
		return matching
	}

	seen := make(map[security]bool)
	for _, ep := range all {
		if requestURL == "" && unspecifiedHost(ep.EndpointURL) {
			continue
		}
		k := security{ep.SecurityPolicyURI, ep.SecurityMode}
		if seen[k] {
			continue
		}
		seen[k] = true

		rewritten := *ep
		if requestURL != "" {
			rewritten.EndpointURL = requestURL
		}
		matching = append(matching, &rewritten)
	}
	return matching
}

// normalizeEndpointURL returns u in the form endpoint URLs are compared in:
// case and a trailing slash do not distinguish two URLs.
func normalizeEndpointURL(u string) string {
	return strings.TrimSuffix(strings.ToLower(u), "/")
}

// unspecifiedHost reports whether endpointURL names an unspecified address,
// which a server can listen on and a client cannot connect to.
func unspecifiedHost(endpointURL string) bool {
	u, err := url.Parse(endpointURL)
	if err != nil {
		return false
	}
	switch u.Hostname() {
	case "", "0.0.0.0", "::":
		return true
	}
	return false
}
