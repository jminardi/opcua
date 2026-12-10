package server

import (
	"testing"

	"github.com/gopcua/opcua/id"
	"github.com/gopcua/opcua/ua"
	"github.com/stretchr/testify/require"
)

// TestDescriptionIsLocalizedText checks that nodes built by NewVariableNode
// and NewFolderNode store a LocalizedText in the Description attribute.
// Previously they stored a uint32 NodeClass, so reading the attribute through
// Node.Description() panicked on the type assertion.
func TestDescriptionIsLocalizedText(t *testing.T) {
	v := NewVariableNode(ua.NewNumericNodeID(1, 100), "temperature", int32(7))
	require.Equal(t, "temperature", v.Description().Text)

	f := NewFolderNode(ua.NewNumericNodeID(1, 101), "sensors")
	require.Equal(t, "sensors", f.Description().Text)
}

// TestDataTypeSurvivesClientWrite checks that DataType() tolerates a value
// written by a client. The Write service stores client-supplied values
// without validation, and the DataType attribute is spec-typed NodeId, so a
// write stores a *ua.NodeID where DataType() previously asserted
// *ua.ExpandedNodeID — panicking the server on the next Browse that resolved
// a reference to the node.
func TestDataTypeSurvivesClientWrite(t *testing.T) {
	n := NewVariableNode(ua.NewNumericNodeID(1, 102), "count", int32(0))

	// what AttributeService.Write does with a client WriteValue for the
	// DataType attribute. The returned status is ignored: SetAttribute
	// stores the value regardless.
	_ = n.SetAttribute(ua.AttributeIDDataType, DataValueFromValue(ua.NewNumericNodeID(0, id.Int32)))

	dt := n.DataType()
	require.NotNil(t, dt)
	require.NotNil(t, dt.NodeID)
	require.Equal(t, uint32(id.Int32), dt.NodeID.IntID())
}
func TestNamespaceAttributeDataTypeReturnsNodeID(t *testing.T) {
	ns := NewNameSpace("test")
	nodeID := ua.NewStringNodeID(1, "x")

	n := NewNode(
		nodeID,
		Attributes{
			ua.AttributeIDBrowseName:  DataValueFromValue(&ua.QualifiedName{Name: "x"}),
			ua.AttributeIDDisplayName: DataValueFromValue(&ua.LocalizedText{Text: "x"}),
			ua.AttributeIDNodeClass:   DataValueFromValue(uint32(ua.NodeClassVariable)),
			ua.AttributeIDDataType:    DataValueFromValue(ua.NewNumericExpandedNodeID(0, id.Double)),
		},
		nil,
		nil,
	)

	ns.AddNode(n)

	dv := ns.Attribute(nodeID, ua.AttributeIDDataType)

	require.Equal(t, ua.StatusOK, dv.Status)
	require.NotNil(t, dv.Value.NodeID())
	require.Equal(t, ua.TypeIDNodeID, dv.Value.Type())
	require.Equal(t, uint32(id.Double), dv.Value.NodeID().IntID())
}

func TestNamespaceAttributeMissingNodeClassReturnsBadAttributeIDInvalid(t *testing.T) {
	ns := NewNameSpace("test")
	nodeID := ua.NewStringNodeID(1, "x")

	n := NewNode(
		nodeID,
		Attributes{
			ua.AttributeIDBrowseName:  DataValueFromValue(&ua.QualifiedName{Name: "x"}),
			ua.AttributeIDDisplayName: DataValueFromValue(&ua.LocalizedText{Text: "x"}),
		},
		nil,
		nil,
	)

	ns.AddNode(n)

	require.NotPanics(t, func() {
		dv := ns.Attribute(nodeID, ua.AttributeIDNodeClass)
		require.Equal(t, ua.StatusBadAttributeIDInvalid, dv.Status)
	})
}

// TestNodeTypeDefinition checks that a node's type definition comes from its
// HasTypeDefinition reference or its node class, and never from its DataType
// attribute.
func TestNodeTypeDefinition(t *testing.T) {
	t.Run("variable defaults to BaseDataVariableType", func(t *testing.T) {
		n := NewNode(ua.NewStringNodeID(1, "v"), map[ua.AttributeID]*ua.DataValue{
			ua.AttributeIDNodeClass: DataValueFromValue(uint32(ua.NodeClassVariable)),
		}, nil, nil)
		require.Equal(t, uint32(id.BaseDataVariableType), n.TypeDefinition().NodeID.IntID())
	})

	t.Run("object defaults to BaseObjectType", func(t *testing.T) {
		n := NewNode(ua.NewStringNodeID(1, "o"), map[ua.AttributeID]*ua.DataValue{
			ua.AttributeIDNodeClass: DataValueFromValue(uint32(ua.NodeClassObject)),
		}, nil, nil)
		require.Equal(t, uint32(id.BaseObjectType), n.TypeDefinition().NodeID.IntID())
	})

	t.Run("the DataType attribute is not the type definition", func(t *testing.T) {
		n := NewNode(ua.NewStringNodeID(1, "v"), map[ua.AttributeID]*ua.DataValue{
			ua.AttributeIDNodeClass: DataValueFromValue(uint32(ua.NodeClassVariable)),
			ua.AttributeIDDataType:  DataValueFromValue(ua.NewNumericNodeID(0, id.Double)),
		}, nil, nil)
		require.Equal(t, uint32(id.BaseDataVariableType), n.TypeDefinition().NodeID.IntID())
	})

	t.Run("SetTypeDefinition wins and replaces", func(t *testing.T) {
		n := NewNode(ua.NewStringNodeID(1, "f"), map[ua.AttributeID]*ua.DataValue{
			ua.AttributeIDNodeClass: DataValueFromValue(uint32(ua.NodeClassObject)),
		}, nil, nil)
		n.SetTypeDefinition(ua.NewNumericExpandedNodeID(0, id.FolderType), "FolderType", ua.NodeClassObjectType)
		require.Equal(t, uint32(id.FolderType), n.TypeDefinition().NodeID.IntID())

		// Browse skips a reference with any of these nil.
		require.Len(t, n.refs, 1)
		require.NotNil(t, n.refs[0].BrowseName)
		require.NotNil(t, n.refs[0].DisplayName)
		require.NotNil(t, n.refs[0].TypeDefinition)

		n.SetTypeDefinition(ua.NewNumericExpandedNodeID(0, id.BaseObjectType), "BaseObjectType", ua.NodeClassObjectType)
		require.Len(t, n.refs, 1)
		require.Equal(t, uint32(id.BaseObjectType), n.TypeDefinition().NodeID.IntID())
	})
}

// TestBrowseTypeDefinitionIsNotTheDataType checks the TypeDefinition that
// Browse returns for a Variable whose DataType attribute holds a data type.
func TestBrowseTypeDefinitionIsNotTheDataType(t *testing.T) {
	s := New()
	ns := NewNodeNameSpace(s, "test")
	parent := ns.Objects()

	child := ns.AddNewVariableNode("temperature", float64(21.5))
	require.NoError(t, child.SetAttribute(ua.AttributeIDDataType, DataValueFromValue(ua.NewNumericNodeID(0, id.Double))))
	parent.AddRef(child, id.HasComponent, true)

	folder := NewFolderNode(ua.NewStringNodeID(ns.ID(), "folder"), "folder")
	folder.SetTypeDefinition(ua.NewNumericExpandedNodeID(0, id.FolderType), "FolderType", ua.NodeClassObjectType)
	ns.AddNode(folder)
	parent.AddRef(folder, id.HasComponent, true)

	res := callBrowse(t, &ViewService{srv: s}, parent.ID(), 0)
	require.Equal(t, ua.StatusGood, res.StatusCode)

	got := map[string]uint32{}
	for _, r := range res.References {
		got[r.BrowseName.Name] = r.TypeDefinition.NodeID.IntID()
	}
	require.Equal(t, uint32(id.BaseDataVariableType), got["temperature"])
	require.Equal(t, uint32(id.FolderType), got["folder"])
}
