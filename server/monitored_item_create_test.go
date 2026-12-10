// Copyright 2018-2026 opcua authors. All rights reserved.
// Use of this source code is governed by a MIT-style license that can be
// found in the LICENSE file.

package server

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/gopcua/opcua/ua"
)

// createMonitoredItems has sess create one monitored item on the Value
// attribute of each node and returns the per-item results.
func createMonitoredItems(t *testing.T, srv *Server, sess *session, subID uint32, nodes ...*ua.NodeID) []*ua.MonitoredItemCreateResult {
	t.Helper()

	items := make([]*ua.MonitoredItemCreateRequest, len(nodes))
	for i, n := range nodes {
		items[i] = &ua.MonitoredItemCreateRequest{
			ItemToMonitor:  &ua.ReadValueID{NodeID: n, AttributeID: ua.AttributeIDValue},
			MonitoringMode: ua.MonitoringModeReporting,
			RequestedParameters: &ua.MonitoringParameters{
				ClientHandle:     uint32(i + 1),
				SamplingInterval: 100,
				QueueSize:        1,
				DiscardOldest:    true,
			},
		}
	}
	respI, err := srv.MonitoredItemService.CreateMonitoredItems(nil, &ua.CreateMonitoredItemsRequest{
		RequestHeader:  &ua.RequestHeader{AuthenticationToken: sess.AuthTokenID},
		SubscriptionID: subID,
		ItemsToCreate:  items,
	}, 0)
	require.NoError(t, err)
	resp, ok := respI.(*ua.CreateMonitoredItemsResponse)
	require.True(t, ok, "expected *ua.CreateMonitoredItemsResponse, got %T", respI)
	require.Len(t, resp.Results, len(nodes))
	return resp.Results
}

// monitoredItemCount reads the number of monitored items under the service
// lock.
func monitoredItemCount(srv *Server) int {
	srv.MonitoredItemService.Mu.Lock()
	defer srv.MonitoredItemService.Mu.Unlock()
	return len(srv.MonitoredItemService.Items)
}

// Part 4 §5.13.2: an item whose node the server does not have gets the
// per-item status Bad_NodeIdUnknown, and the remaining items of the request
// are still created.
//
// The test covers both kinds of namespace. A MapNamespace has no Node objects,
// so a check that looks a node up with Server.Node would reject every item on
// a map-backed server.
func TestCreateMonitoredItemsRejectsUnknownNode(t *testing.T) {
	srv := New()
	srv.initHandlers()

	nodeNS := NewNodeNameSpace(srv, "nodes")
	v := nodeNS.AddNewVariableStringNode("known", int32(5))
	nodeNS.Objects().AddRef(v, RefTypeIDHasComponent, true)

	mapNS := NewMapNamespace(srv, "map")
	mapNS.Data["known"] = 123.4

	sess := srv.sb.NewSession()
	subID := createSubscription(t, srv, sess)

	results := createMonitoredItems(t, srv, sess, subID,
		ua.NewStringNodeID(nodeNS.ID(), "known"),
		ua.NewStringNodeID(nodeNS.ID(), "missing"),
		ua.NewStringNodeID(mapNS.ID(), "known"),
		ua.NewStringNodeID(mapNS.ID(), "missing"),
		ua.NewStringNodeID(mapNS.ID()+100, "known"),
	)

	want := []struct {
		name   string
		status ua.StatusCode
	}{
		{"a node of a NodeNameSpace", ua.StatusOK},
		{"a missing node of a NodeNameSpace", ua.StatusBadNodeIDUnknown},
		{"a key of a MapNamespace", ua.StatusOK},
		{"a missing key of a MapNamespace", ua.StatusBadNodeIDUnknown},
		{"a namespace index the server does not have", ua.StatusBadNodeIDUnknown},
	}
	created := 0
	for i, w := range want {
		require.Equal(t, w.status, results[i].StatusCode, w.name)
		if w.status == ua.StatusOK {
			require.NotZero(t, results[i].MonitoredItemID, w.name)
			created++
		} else {
			require.Zero(t, results[i].MonitoredItemID, w.name)
		}
	}
	require.Equal(t, created, monitoredItemCount(srv), "a rejected item must not be registered")
}

// Part 4 §5.13.2: CreateMonitoredItems answers Bad_SubscriptionIdInvalid for
// an id that names no subscription. A subscription of another session gets
// the same answer.
func TestCreateMonitoredItemsRejectsSubscriptionTheSessionDoesNotOwn(t *testing.T) {
	srv, _, subID, _ := monitoredItemFixture(t)
	other := srv.sb.NewSession()
	before := monitoredItemCount(srv)

	tests := []struct {
		name  string
		subID uint32
	}{
		{"an id that names no subscription", subID + 1000},
		{"the subscription of another session", subID},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			respI, err := srv.MonitoredItemService.CreateMonitoredItems(nil, &ua.CreateMonitoredItemsRequest{
				RequestHeader:  &ua.RequestHeader{AuthenticationToken: other.AuthTokenID},
				SubscriptionID: tt.subID,
				ItemsToCreate: []*ua.MonitoredItemCreateRequest{{
					ItemToMonitor:       &ua.ReadValueID{NodeID: ua.NewNumericNodeID(0, 2258), AttributeID: ua.AttributeIDValue},
					MonitoringMode:      ua.MonitoringModeReporting,
					RequestedParameters: &ua.MonitoringParameters{ClientHandle: 1},
				}},
			}, 0)
			require.Nil(t, respI, "no response expected next to a status code error")
			require.Error(t, err)
			got, ok := err.(ua.StatusCode)
			require.True(t, ok, "expected a ua.StatusCode error, got %T: %v", err, err)
			require.Equal(t, ua.StatusBadSubscriptionIDInvalid, got)
			require.Equal(t, before, monitoredItemCount(srv), "no item may be created")
		})
	}
}
