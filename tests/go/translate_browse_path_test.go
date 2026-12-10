//go:build integration
// +build integration

package uatest2

import (
	"context"
	"testing"

	"github.com/gopcua/opcua"
	"github.com/gopcua/opcua/id"
	"github.com/gopcua/opcua/ua"
	"github.com/stretchr/testify/require"
)

// TestTranslateBrowsePathsToNodeIDs resolves browse paths with the client's
// Node.TranslateBrowsePathsToNodeIDs against the in-process server, so the
// request and the response cross the wire.
func TestTranslateBrowsePathsToNodeIDs(t *testing.T) {
	ctx := context.Background()

	srv := startServer()
	defer srv.Close()

	c, err := opcua.NewClient("opc.tcp://localhost:4840", opcua.SecurityMode(ua.MessageSecurityModeNone))
	require.NoError(t, err, "NewClient failed")
	require.NoError(t, c.Connect(ctx), "Connect failed")
	defer c.Close(ctx)

	// startServer links the Objects folder of "NodeNamespace" (namespace 1)
	// below the standard Objects folder and puts rw_bool below it. Both
	// BrowseNames are in namespace 0.
	objects := c.Node(ua.NewNumericNodeID(0, id.ObjectsFolder))

	t.Run("a path across two namespaces", func(t *testing.T) {
		got, err := objects.TranslateBrowsePathsToNodeIDs(ctx, []*ua.QualifiedName{
			{Name: "NodeNamespace"},
			{Name: "rw_bool"},
		})
		require.NoError(t, err)
		require.Equal(t, "ns=1;s=rw_bool", got.String())
	})

	t.Run("a name that does not exist", func(t *testing.T) {
		_, err := objects.TranslateBrowsePathsToNodeIDs(ctx, []*ua.QualifiedName{
			{Name: "NodeNamespace"},
			{Name: "missing"},
		})
		require.ErrorIs(t, err, ua.StatusBadNoMatch)
	})

	t.Run("an unknown starting node", func(t *testing.T) {
		_, err := c.Node(ua.NewStringNodeID(1, "missing")).TranslateBrowsePathsToNodeIDs(ctx, []*ua.QualifiedName{
			{Name: "rw_bool"},
		})
		require.ErrorIs(t, err, ua.StatusBadNodeIDUnknown)
	})
}
