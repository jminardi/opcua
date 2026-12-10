// Copyright 2018-2026 opcua authors. All rights reserved.
// Use of this source code is governed by a MIT-style license that can be
// found in the LICENSE file.

package server

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/gopcua/opcua/ua"
)

// monitoredItemCount reads the number of monitored items under the service
// lock.
func monitoredItemCount(srv *Server) int {
	srv.MonitoredItemService.Mu.Lock()
	defer srv.MonitoredItemService.Mu.Unlock()
	return len(srv.MonitoredItemService.Items)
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
