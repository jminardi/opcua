package server

import (
	"testing"

	"github.com/gopcua/opcua/id"
	"github.com/gopcua/opcua/ua"
	"github.com/stretchr/testify/require"
)

// readValue reads the Value attribute of a node in namespace 0 the way the
// Read service does.
func readValue(t *testing.T, s *Server, nodeID uint32) *ua.DataValue {
	t.Helper()
	ns, err := s.Namespace(0)
	require.NoError(t, err)
	dv := ns.Attribute(ua.NewNumericNodeID(0, nodeID), ua.AttributeIDValue)
	require.NotNil(t, dv)
	return dv
}

// TestOperationLimitsArePublishedAndNonZero reads each operation limit the
// server publishes. OPC 10000-5 §6.3.11: "Any operational limits Property
// that is provided shall have a non zero value."
func TestOperationLimitsArePublishedAndNonZero(t *testing.T) {
	s := New()

	for _, tc := range []struct {
		name string
		id   uint32
	}{
		{"MaxNodesPerRead", id.Server_ServerCapabilities_OperationLimits_MaxNodesPerRead},
		{"MaxNodesPerWrite", id.Server_ServerCapabilities_OperationLimits_MaxNodesPerWrite},
		{"MaxNodesPerBrowse", id.Server_ServerCapabilities_OperationLimits_MaxNodesPerBrowse},
		{"MaxNodesPerRegisterNodes", id.Server_ServerCapabilities_OperationLimits_MaxNodesPerRegisterNodes},
		{"MaxMonitoredItemsPerCall", id.Server_ServerCapabilities_OperationLimits_MaxMonitoredItemsPerCall},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dv := readValue(t, s, tc.id)
			require.Equal(t, ua.StatusOK, dv.Status)
			require.NotNil(t, dv.Value)
			limit, ok := dv.Value.Value().(uint32)
			require.True(t, ok, "%s must be a UInt32, got %T", tc.name, dv.Value.Value())
			require.NotZero(t, limit)
		})
	}
}

// TestMaxBrowseContinuationPointsIsPublished reads the property a client
// checks before it relies on BrowseNext. OPC 10000-5 §6.3.2 lists it as a
// mandatory UInt16 and defines zero as no restriction.
func TestMaxBrowseContinuationPointsIsPublished(t *testing.T) {
	s := New()

	dv := readValue(t, s, id.Server_ServerCapabilities_MaxBrowseContinuationPoints)
	require.Equal(t, ua.StatusOK, dv.Status)
	require.NotNil(t, dv.Value)
	_, ok := dv.Value.Value().(uint16)
	require.True(t, ok, "MaxBrowseContinuationPoints must be a UInt16, got %T", dv.Value.Value())
}

// TestServiceLevelIsHealthyAndAddsNoReference reads ServiceLevel and browses
// its parent. OPC 10000-5 §6.3.1 lists it as a mandatory Byte property of
// Server, and OPC 10000-4 §6.6.2.4.2 defines 200 to 255 as the Healthy
// sub-range.
//
// The standard node set already references ServiceLevel from Server, so the
// node the server registers must not add a reference. The test compares the
// number of times a Browse of Server lists ServiceLevel with the number for
// Auditing, a sibling property that the server does not register.
func TestServiceLevelIsHealthyAndAddsNoReference(t *testing.T) {
	s := New()

	dv := readValue(t, s, id.Server_ServiceLevel)
	require.Equal(t, ua.StatusOK, dv.Status)
	require.NotNil(t, dv.Value)
	level, ok := dv.Value.Value().(uint8)
	require.True(t, ok, "ServiceLevel must be a Byte, got %T", dv.Value.Value())
	require.GreaterOrEqual(t, level, uint8(200))

	listed := map[uint32]int{}
	for _, r := range callBrowse(t, &ViewService{srv: s}, ua.NewNumericNodeID(0, id.Server), 0).References {
		if r.NodeID != nil && r.NodeID.NodeID != nil {
			listed[r.NodeID.NodeID.IntID()]++
		}
	}
	require.NotZero(t, listed[id.Server_Auditing], "a Browse of Server must list Auditing")
	require.Equal(t, listed[id.Server_Auditing], listed[id.Server_ServiceLevel],
		"a Browse of Server must list ServiceLevel as often as an unregistered sibling")
}
