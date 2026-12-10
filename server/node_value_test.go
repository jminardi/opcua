// Copyright 2018-2026 opcua authors. All rights reserved.
// Use of this source code is governed by a MIT-style license that can be
// found in the LICENSE file.

package server

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/gopcua/opcua/ua"
)

func int32DataValue(v int32) *ua.DataValue {
	return &ua.DataValue{EncodingMask: ua.DataValueValue, Value: ua.MustVariant(v)}
}

// A node answers its Value attribute from the ValueFunc it was built with
// until a value is written, and from the written value afterwards.
func TestNodeValueComesFromTheLastWrite(t *testing.T) {
	calls := 0
	n := NewNode(ua.NewStringNodeID(1, "v"), nil, nil, func() *ua.DataValue {
		calls++
		return int32DataValue(1)
	})

	require.Equal(t, int32(1), n.Value().Value.Value())
	a, err := n.Attribute(ua.AttributeIDValue)
	require.NoError(t, err)
	require.Equal(t, int32(1), a.Value.Value.Value())
	require.Equal(t, 2, calls, "the ValueFunc answers until a value is written")

	written := int32DataValue(2)
	require.NoError(t, n.SetAttribute(ua.AttributeIDValue, written))
	require.Same(t, written, n.Value())
	a, err = n.Attribute(ua.AttributeIDValue)
	require.NoError(t, err)
	require.Same(t, written, a.Value)
	require.Equal(t, 2, calls, "the ValueFunc is not called after a write")

	// A node added with AddVariable carries the written value.
	parent := NewNode(ua.NewStringNodeID(1, "parent"), nil, nil, nil)
	require.Same(t, written, parent.AddVariable(n).Value())

	// Writing nil leaves the node without a value, as it did before.
	require.NoError(t, n.SetAttribute(ua.AttributeIDValue, nil))
	require.Nil(t, n.Value())
	_, err = n.Attribute(ua.AttributeIDValue)
	require.Equal(t, ua.StatusBadAttributeIDInvalid, err)
}

// A server that mirrors a process writes every node on every cycle, so the
// two tests below hold the write path to no allocation for each value.

func TestNodeSetValueDoesNotAllocate(t *testing.T) {
	n := NewNode(ua.NewStringNodeID(1, "v"), nil, nil, nil)
	dv := int32DataValue(1)

	allocs := testing.AllocsPerRun(100, func() {
		if err := n.SetAttribute(ua.AttributeIDValue, dv); err != nil {
			t.Fatal(err)
		}
	})
	require.Zero(t, allocs, "writing a value must not allocate")
}

func TestChangeNotificationWithoutMonitoredItemsDoesNotAllocate(t *testing.T) {
	srv := New()
	srv.initHandlers()
	nodeID := ua.NewStringNodeID(1, "v")

	allocs := testing.AllocsPerRun(100, func() {
		srv.ChangeNotification(nodeID)
	})
	require.Zero(t, allocs, "a change of a node nobody monitors must not allocate")
}

// BenchmarkNodeWriteWithoutMonitoredItems is one write as a NodeNameSpace
// performs it: store the value, then tell the monitored item service.
func BenchmarkNodeWriteWithoutMonitoredItems(b *testing.B) {
	srv := New()
	srv.initHandlers()
	nodeID := ua.NewStringNodeID(1, "v")
	n := NewNode(nodeID, nil, nil, nil)
	dv := int32DataValue(1)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := n.SetAttribute(ua.AttributeIDValue, dv); err != nil {
			b.Fatal(err)
		}
		srv.ChangeNotification(nodeID)
	}
}
