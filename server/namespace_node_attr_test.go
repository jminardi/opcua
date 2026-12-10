package server

import (
	"testing"

	"github.com/gopcua/opcua/ua"
	"github.com/stretchr/testify/require"
)

// TestArrayDimensionsDefaultForVariable reads ArrayDimensions from Variables
// that do not set the attribute. OPC UA Part 3 §5.6.2: "The number of
// elements shall be equal to the number of dimensions of the Value. This
// Attribute shall be null if the Value is not an array." and "If the maximum
// is unknown the value shall be 0."
func TestArrayDimensionsDefaultForVariable(t *testing.T) {
	s := New()
	ns := NewNodeNameSpace(s, "test")
	ns.AddNewVariableStringNode("scalar", int32(5))
	ns.AddNewVariableStringNode("array", []int32{1, 2, 3})

	dv := ns.Attribute(ua.NewStringNodeID(ns.ID(), "scalar"), ua.AttributeIDArrayDimensions)
	require.NotNil(t, dv)
	require.Equal(t, ua.StatusOK, dv.Status)
	require.Nil(t, dv.Value, "ArrayDimensions of a scalar must be null")

	dv = ns.Attribute(ua.NewStringNodeID(ns.ID(), "array"), ua.AttributeIDArrayDimensions)
	require.NotNil(t, dv)
	require.Equal(t, ua.StatusOK, dv.Status)
	require.NotNil(t, dv.Value)
	require.Equal(t, []uint32{0}, dv.Value.Value(),
		"ArrayDimensions of a one-dimensional array of unknown maximum length must be [0]")
}

// TestArrayDimensionsKeepsTheValueANodeSets checks that the default does not
// replace an ArrayDimensions attribute that a node sets.
func TestArrayDimensionsKeepsTheValueANodeSets(t *testing.T) {
	s := New()
	ns := NewNodeNameSpace(s, "test")
	n := ns.AddNewVariableStringNode("array", []int32{1, 2, 3})
	require.NoError(t, n.SetAttribute(ua.AttributeIDArrayDimensions, DataValueFromValue([]uint32{3})))

	dv := ns.Attribute(ua.NewStringNodeID(ns.ID(), "array"), ua.AttributeIDArrayDimensions)
	require.NotNil(t, dv)
	require.Equal(t, ua.StatusOK, dv.Status)
	require.Equal(t, []uint32{3}, dv.Value.Value())
}

// TestVariableDefaultsDoNotApplyToOtherNodeClasses checks that an Object
// still refuses both attributes. They are attributes of the Variable
// NodeClass (OPC UA Part 3 §5.6.2).
func TestVariableDefaultsDoNotApplyToOtherNodeClasses(t *testing.T) {
	s := New()
	ns := NewNodeNameSpace(s, "test")

	for _, attr := range []ua.AttributeID{ua.AttributeIDArrayDimensions, ua.AttributeIDAccessLevelEx} {
		dv := ns.Attribute(ns.Objects().ID(), attr)
		require.NotNil(t, dv)
		require.Equal(t, ua.StatusBadAttributeIDInvalid, dv.Status, "attribute %d", attr)
	}
}

// TestAccessLevelExMirrorsAccessLevel reads AccessLevelEx from a Variable
// that sets AccessLevel only. OPC UA Part 3 §5.6.2: "The AccessLevelEx is an
// extended version of the AccessLevel attribute and as such contains the 8
// bits of the AccessLevel attribute as the first 8 bits."
func TestAccessLevelExMirrorsAccessLevel(t *testing.T) {
	s := New()
	ns := NewNodeNameSpace(s, "test")

	const level = uint8(ua.AccessLevelTypeCurrentRead | ua.AccessLevelTypeHistoryRead)
	n := ns.AddNewVariableStringNode("ro", int32(1))
	require.NoError(t, n.SetAttribute(ua.AttributeIDAccessLevel, DataValueFromValue(level)))

	dv := ns.Attribute(ua.NewStringNodeID(ns.ID(), "ro"), ua.AttributeIDAccessLevelEx)
	require.NotNil(t, dv)
	require.Equal(t, ua.StatusOK, dv.Status)
	require.NotNil(t, dv.Value)
	got, ok := dv.Value.Value().(uint32)
	require.True(t, ok, "AccessLevelEx must be a UInt32, got %T", dv.Value.Value())
	require.Equal(t, uint32(level), got)
}

// TestAccessLevelExWithoutAccessLevelMatchesNodeAccess reads AccessLevelEx
// from a Variable that sets no AccessLevel. Node.Access permits reads and
// writes of such a node, and AccessLevelEx must report the same.
func TestAccessLevelExWithoutAccessLevelMatchesNodeAccess(t *testing.T) {
	s := New()
	ns := NewNodeNameSpace(s, "test")
	n := ns.AddNewVariableStringNode("open", int32(5))

	dv := ns.Attribute(ua.NewStringNodeID(ns.ID(), "open"), ua.AttributeIDAccessLevelEx)
	require.NotNil(t, dv)
	require.Equal(t, ua.StatusOK, dv.Status)
	require.NotNil(t, dv.Value)
	got, ok := dv.Value.Value().(uint32)
	require.True(t, ok, "AccessLevelEx must be a UInt32, got %T", dv.Value.Value())

	for _, flag := range []ua.AccessLevelType{ua.AccessLevelTypeCurrentRead, ua.AccessLevelTypeCurrentWrite} {
		require.Equal(t, n.Access(flag), got&uint32(flag) != 0, "access flag %d", flag)
	}
}
