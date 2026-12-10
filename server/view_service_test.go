package server

import (
	"fmt"
	"math"
	"testing"

	"github.com/gopcua/opcua/id"
	"github.com/gopcua/opcua/ua"
	"github.com/stretchr/testify/require"
)

// browseTestServer builds a server whose Objects node has childCount children,
// and returns a ViewService plus the parent node id to browse.
func browseTestServer(t *testing.T, childCount int) (*ViewService, *ua.NodeID) {
	t.Helper()

	s := New()
	ns := NewNodeNameSpace(s, "test")
	parent := ns.Objects()
	for i := 0; i < childCount; i++ {
		child := ns.AddNewVariableNode(fmt.Sprintf("var%04d", i), int32(i))
		parent.AddRef(child, id.HasComponent, true)
	}
	return &ViewService{srv: s}, parent.ID()
}

func browseDesc(nodeID *ua.NodeID) *ua.BrowseDescription {
	return &ua.BrowseDescription{
		NodeID:          nodeID,
		BrowseDirection: ua.BrowseDirectionForward,
		ReferenceTypeID: ua.NewTwoByteNodeID(0),
		IncludeSubtypes: true,
		ResultMask:      uint32(ua.BrowseResultMaskAll),
	}
}

func callBrowse(t *testing.T, vs *ViewService, nodeID *ua.NodeID, maxRefs uint32) *ua.BrowseResult {
	t.Helper()
	req := &ua.BrowseRequest{
		RequestHeader:                 &ua.RequestHeader{},
		RequestedMaxReferencesPerNode: maxRefs,
		NodesToBrowse:                 []*ua.BrowseDescription{browseDesc(nodeID)},
	}
	resp, err := vs.Browse(nil, req, 0)
	require.NoError(t, err)
	br, ok := resp.(*ua.BrowseResponse)
	require.True(t, ok, "expected *ua.BrowseResponse, got %T", resp)
	require.Len(t, br.Results, 1)
	return br.Results[0]
}

func callBrowseNext(t *testing.T, vs *ViewService, cp []byte, release bool) *ua.BrowseResult {
	t.Helper()
	req := &ua.BrowseNextRequest{
		RequestHeader:             &ua.RequestHeader{},
		ReleaseContinuationPoints: release,
		ContinuationPoints:        [][]byte{cp},
	}
	resp, err := vs.BrowseNext(nil, req, 0)
	require.NoError(t, err)
	bn, ok := resp.(*ua.BrowseNextResponse)
	require.True(t, ok, "expected *ua.BrowseNextResponse, got %T", resp)
	require.Len(t, bn.Results, 1)
	return bn.Results[0]
}

// refKey identifies a reference well enough to detect duplicates across pages.
func refKey(r *ua.ReferenceDescription) string {
	return r.ReferenceTypeID.String() + "|" + r.NodeID.String()
}

// TestContinuationPointRoundTrip checks the stateless continuation point
// encode/decode is lossless for the fields BrowseNext relies on, and that a
// malformed point is rejected with BadContinuationPointInvalid.
func TestContinuationPointRoundTrip(t *testing.T) {
	vs := &ViewService{}

	bd := &ua.BrowseDescription{
		NodeID:          ua.NewStringNodeID(2, "the-parent"),
		BrowseDirection: ua.BrowseDirectionInverse,
		ReferenceTypeID: ua.NewNumericNodeID(0, id.HasComponent),
		IncludeSubtypes: true,
		NodeClassMask:   uint32(ua.NodeClassVariable),
		ResultMask:      uint32(ua.BrowseResultMaskAll),
	}

	cp, err := vs.encodeContinuationPoint(bd, 42, 100)
	require.NoError(t, err)

	gotBD, offset, maxRefs, err := vs.decodeContinuationPoint(cp)
	require.NoError(t, err)
	require.Equal(t, uint32(42), offset)
	require.Equal(t, uint32(100), maxRefs)
	require.True(t, gotBD.NodeID.Equal(bd.NodeID), "node id round-trip")
	require.Equal(t, bd.BrowseDirection, gotBD.BrowseDirection)
	require.True(t, gotBD.ReferenceTypeID.Equal(bd.ReferenceTypeID))
	require.Equal(t, bd.IncludeSubtypes, gotBD.IncludeSubtypes)
	require.Equal(t, bd.NodeClassMask, gotBD.NodeClassMask)
	require.Equal(t, bd.ResultMask, gotBD.ResultMask)

	for _, bad := range [][]byte{nil, {}, {1, 2, 3}, {1, 2, 3, 4, 5, 6, 7}} {
		_, _, _, err := vs.decodeContinuationPoint(bad)
		require.Equal(t, ua.StatusBadContinuationPointInvalid, err, "short cp %v", bad)
	}
}

// TestBrowseNoLimitReturnsNoContinuationPoint checks that when the client does
// not set RequestedMaxReferencesPerNode the server returns everything in one
// response with no continuation point (the zero-cost path).
func TestBrowseNoLimitReturnsNoContinuationPoint(t *testing.T) {
	vs, parentID := browseTestServer(t, 100)

	res := callBrowse(t, vs, parentID, 0)
	require.Equal(t, ua.StatusOK, res.StatusCode)
	require.Empty(t, res.ContinuationPoint, "no continuation point when unlimited")
	require.GreaterOrEqual(t, len(res.References), 100)
}

// TestBrowseWithContinuationCollectsAllRefsOnce drives a full Browse +
// BrowseNext paging loop and asserts it yields exactly the same set of
// references as a single unpaged Browse, each one exactly once.
func TestBrowseWithContinuationCollectsAllRefsOnce(t *testing.T) {
	const childCount = 250
	const pageSize = 10

	vs, parentID := browseTestServer(t, childCount)

	// ground truth: one unpaged browse
	want := map[string]int{}
	for _, r := range callBrowse(t, vs, parentID, 0).References {
		want[refKey(r)]++
	}
	require.GreaterOrEqual(t, len(want), childCount, "ground-truth browse should see all children")
	require.Greater(t, len(want), pageSize, "need more than one page for this test to be meaningful")

	// paged walk
	got := map[string]int{}
	res := callBrowse(t, vs, parentID, pageSize)
	require.Equal(t, ua.StatusOK, res.StatusCode)
	require.LessOrEqual(t, len(res.References), pageSize)
	for _, r := range res.References {
		got[refKey(r)]++
	}

	cp := res.ContinuationPoint
	rounds := 0
	for len(cp) > 0 {
		rounds++
		require.Less(t, rounds, childCount+10, "BrowseNext did not terminate")

		next := callBrowseNext(t, vs, cp, false)
		require.Equal(t, ua.StatusOK, next.StatusCode)
		require.LessOrEqual(t, len(next.References), pageSize)
		for _, r := range next.References {
			got[refKey(r)]++
		}
		cp = next.ContinuationPoint
	}

	require.Equal(t, want, got, "paged browse must yield every reference exactly once")
	for k, n := range got {
		require.Equal(t, 1, n, "reference %s returned %d times", k, n)
	}
}

// TestBrowseNextReleaseContinuationPoints checks that releasing a continuation
// point is acknowledged with no references and no further point (stateless, so
// it is a no-op acknowledgement).
func TestBrowseNextReleaseContinuationPoints(t *testing.T) {
	vs, parentID := browseTestServer(t, 50)

	first := callBrowse(t, vs, parentID, 10)
	require.NotEmpty(t, first.ContinuationPoint)

	res := callBrowseNext(t, vs, first.ContinuationPoint, true)
	require.Equal(t, ua.StatusOK, res.StatusCode)
	require.Empty(t, res.References)
	require.Empty(t, res.ContinuationPoint)
}

// TestBrowseNextInvalidContinuationPoint checks a malformed continuation point
// is reported per-result without failing the whole service call.
func TestBrowseNextInvalidContinuationPoint(t *testing.T) {
	vs, _ := browseTestServer(t, 10)

	res := callBrowseNext(t, vs, []byte{0xde, 0xad}, false)
	require.Equal(t, ua.StatusBadContinuationPointInvalid, res.StatusCode)
}

// TestBrowseNextRejectsZeroMaxRefs checks that a continuation point with maxRefs
// 0 is rejected rather than driving an infinite paging loop. The server never
// emits one, but a replayed or forged point would otherwise loop on empty pages.
func TestBrowseNextRejectsZeroMaxRefs(t *testing.T) {
	vs, parentID := browseTestServer(t, 50)

	// decode must reject it outright
	cp, err := vs.encodeContinuationPoint(browseDesc(parentID), 0, 0)
	require.NoError(t, err)
	_, _, _, err = vs.decodeContinuationPoint(cp)
	require.Equal(t, ua.StatusBadContinuationPointInvalid, err)

	// BrowseNext must surface it as a terminal error, not a loopable empty page + CP.
	res := callBrowseNext(t, vs, cp, false)
	require.Equal(t, ua.StatusBadContinuationPointInvalid, res.StatusCode)
	require.Empty(t, res.ContinuationPoint, "must not return a continuation point that would re-loop")
}

// TestSuitableRefTypeWithoutSubtypes checks that reference types are only
// matched by subtype when IncludeSubtypes is true. Previously the index-based
// delete loop kept deleting the same slot until the slice ran out of bounds
// and panicked, and even the fixed filter still matched subtypes with
// IncludeSubtypes=false.
func TestSuitableRefTypeWithoutSubtypes(t *testing.T) {
	s := New()

	references := ua.NewNumericNodeID(0, id.References)
	hasSubtype := ua.NewNumericNodeID(0, id.HasSubtype)

	require.NotPanics(t, func() {
		require.False(t, suitableRefType(s, references, hasSubtype, false),
			"HasSubtype must not match when subtypes are excluded")
	})
	require.True(t, suitableRefType(s, references, hasSubtype, true),
		"HasSubtype must match when subtypes are included")
	require.True(t, suitableRefType(s, references, references, false),
		"exact reference type must always match")
	require.False(t, suitableRefType(s, references, ua.NewNumericNodeID(0, id.HierarchicalReferences), false),
		"other subtypes must not match when subtypes are excluded")
}

// translateTestServer builds this address space in a NodeNameSpace and returns
// the ids of objects, folder and leaf:
//
//	objects -> folder -> leaf
//	objects -> twin (a) -> shared
//	objects -> twin (b) -> shared
//
// Every reference is a HasComponent reference, and each one has its inverse.
// The two twin nodes have the same BrowseName.
func translateTestServer(t *testing.T) (vs *ViewService, objects, folder, leaf *ua.NodeID) {
	t.Helper()

	s := New()
	ns := NewNodeNameSpace(s, "test")
	root := ns.Objects()

	link := func(parent, child *Node) {
		parent.AddRef(child, id.HasComponent, true)
		child.AddRef(parent, id.HasComponent, false)
	}
	object := func(nodeID, name string) *Node {
		n := NewNode(
			ua.NewStringNodeID(ns.ID(), nodeID),
			Attributes{
				ua.AttributeIDNodeClass:   DataValueFromValue(uint32(ua.NodeClassObject)),
				ua.AttributeIDBrowseName:  DataValueFromValue(&ua.QualifiedName{NamespaceIndex: ns.ID(), Name: name}),
				ua.AttributeIDDisplayName: DataValueFromValue(&ua.LocalizedText{Text: name}),
			},
			nil,
			nil,
		)
		ns.AddNode(n)
		return n
	}
	variable := func(name string) *Node {
		n := ns.AddNewVariableStringNode(name, int32(1))
		require.NoError(t, n.SetAttribute(ua.AttributeIDBrowseName, DataValueFromValue(&ua.QualifiedName{NamespaceIndex: ns.ID(), Name: name})))
		return n
	}

	folderNode := object("folder", "folder")
	link(root, folderNode)
	leafNode := variable("leaf")
	link(folderNode, leafNode)

	shared := variable("shared")
	for _, nodeID := range []string{"twin-a", "twin-b"} {
		twin := object(nodeID, "twin")
		link(root, twin)
		link(twin, shared)
	}

	return &ViewService{srv: s}, root.ID(), folderNode.ID(), leafNode.ID()
}

// pathElement returns a RelativePathElement that follows hierarchical
// references forward to a target named name in namespace 1, which is the
// namespace translateTestServer builds.
func pathElement(name string) *ua.RelativePathElement {
	return &ua.RelativePathElement{
		ReferenceTypeID: ua.NewNumericNodeID(0, id.HierarchicalReferences),
		IncludeSubtypes: true,
		TargetName:      &ua.QualifiedName{NamespaceIndex: 1, Name: name},
	}
}

func browsePathTo(start *ua.NodeID, names ...string) *ua.BrowsePath {
	elems := make([]*ua.RelativePathElement, 0, len(names))
	for _, name := range names {
		elems = append(elems, pathElement(name))
	}
	return &ua.BrowsePath{StartingNode: start, RelativePath: &ua.RelativePath{Elements: elems}}
}

func callTranslate(t *testing.T, vs *ViewService, bps ...*ua.BrowsePath) []*ua.BrowsePathResult {
	t.Helper()
	resp, err := vs.TranslateBrowsePathsToNodeIDs(nil, &ua.TranslateBrowsePathsToNodeIDsRequest{
		RequestHeader: &ua.RequestHeader{},
		BrowsePaths:   bps,
	}, 0)
	require.NoError(t, err)
	tr, ok := resp.(*ua.TranslateBrowsePathsToNodeIDsResponse)
	require.True(t, ok, "expected *ua.TranslateBrowsePathsToNodeIDsResponse, got %T", resp)

	// The server drops a response that it cannot encode, and the client then
	// waits for its request timeout.
	_, err = ua.Encode(resp)
	require.NoError(t, err, "response must be encodable")

	require.Len(t, tr.Results, len(bps))
	return tr.Results
}

func TestTranslateBrowsePathResolvesPath(t *testing.T) {
	vs, objects, _, leaf := translateTestServer(t)

	result := callTranslate(t, vs, browsePathTo(objects, "folder", "leaf"))[0]
	require.Equal(t, ua.StatusOK, result.StatusCode)
	require.Len(t, result.Targets, 1)
	require.True(t, result.Targets[0].TargetID.NodeID.Equal(leaf))
	// The maximum Index value marks a path that was processed completely.
	require.Equal(t, uint32(math.MaxUint32), result.Targets[0].RemainingPathIndex)
}

func TestTranslateBrowsePathResultsMatchRequestOrder(t *testing.T) {
	vs, objects, folder, leaf := translateTestServer(t)

	results := callTranslate(t, vs,
		browsePathTo(objects, "folder", "leaf"),
		browsePathTo(objects, "folder", "missing"),
		browsePathTo(objects, "folder"),
	)
	require.Equal(t, ua.StatusOK, results[0].StatusCode)
	require.True(t, results[0].Targets[0].TargetID.NodeID.Equal(leaf))
	require.Equal(t, ua.StatusBadNoMatch, results[1].StatusCode)
	require.Equal(t, ua.StatusOK, results[2].StatusCode)
	require.True(t, results[2].Targets[0].TargetID.NodeID.Equal(folder))
}

func TestTranslateBrowsePathMatching(t *testing.T) {
	vs, objects, folder, leaf := translateTestServer(t)

	t.Run("a name that does not exist is BadNoMatch with no targets", func(t *testing.T) {
		result := callTranslate(t, vs, browsePathTo(objects, "folder", "missing"))[0]
		require.Equal(t, ua.StatusBadNoMatch, result.StatusCode)
		require.Empty(t, result.Targets)
	})

	t.Run("the namespace index of the name has to match", func(t *testing.T) {
		bp := browsePathTo(objects, "folder")
		bp.RelativePath.Elements[0].TargetName.NamespaceIndex = 0
		require.Equal(t, ua.StatusBadNoMatch, callTranslate(t, vs, bp)[0].StatusCode)
	})

	t.Run("a reference type without subtypes matches only itself", func(t *testing.T) {
		bp := browsePathTo(objects, "folder")
		bp.RelativePath.Elements[0].IncludeSubtypes = false
		require.Equal(t, ua.StatusBadNoMatch, callTranslate(t, vs, bp)[0].StatusCode)

		bp.RelativePath.Elements[0].ReferenceTypeID = ua.NewNumericNodeID(0, id.HasComponent)
		require.Equal(t, ua.StatusOK, callTranslate(t, vs, bp)[0].StatusCode)
	})

	t.Run("a null reference type follows every reference", func(t *testing.T) {
		for _, refType := range []*ua.NodeID{nil, ua.NewTwoByteNodeID(0)} {
			bp := browsePathTo(objects, "folder")
			bp.RelativePath.Elements[0].ReferenceTypeID = refType
			bp.RelativePath.Elements[0].IncludeSubtypes = false
			result := callTranslate(t, vs, bp)[0]
			require.Equal(t, ua.StatusOK, result.StatusCode)
			require.True(t, result.Targets[0].TargetID.NodeID.Equal(folder))
		}
	})

	t.Run("an inverse element follows inverse references", func(t *testing.T) {
		bp := browsePathTo(leaf, "folder")
		require.Equal(t, ua.StatusBadNoMatch, callTranslate(t, vs, bp)[0].StatusCode)

		bp.RelativePath.Elements[0].IsInverse = true
		result := callTranslate(t, vs, bp)[0]
		require.Equal(t, ua.StatusOK, result.StatusCode)
		require.Len(t, result.Targets, 1)
		require.True(t, result.Targets[0].TargetID.NodeID.Equal(folder))
	})

	t.Run("a target that two routes reach is returned once", func(t *testing.T) {
		result := callTranslate(t, vs, browsePathTo(objects, "twin"))[0]
		require.Equal(t, ua.StatusOK, result.StatusCode)
		require.Len(t, result.Targets, 2, "both nodes named twin match")

		result = callTranslate(t, vs, browsePathTo(objects, "twin", "shared"))[0]
		require.Equal(t, ua.StatusOK, result.StatusCode)
		require.Len(t, result.Targets, 1)
	})
}

func TestTranslateBrowsePathOperationErrors(t *testing.T) {
	vs, objects, _, _ := translateTestServer(t)

	t.Run("no starting node", func(t *testing.T) {
		bp := browsePathTo(nil, "folder")
		require.Equal(t, ua.StatusBadNodeIDInvalid, callTranslate(t, vs, bp)[0].StatusCode)
	})

	t.Run("unknown starting node", func(t *testing.T) {
		bp := browsePathTo(ua.NewStringNodeID(1, "missing"), "folder")
		require.Equal(t, ua.StatusBadNodeIDUnknown, callTranslate(t, vs, bp)[0].StatusCode)
	})

	t.Run("starting node in a namespace the server does not have", func(t *testing.T) {
		bp := browsePathTo(ua.NewStringNodeID(99, "missing"), "folder")
		require.Equal(t, ua.StatusBadNodeIDUnknown, callTranslate(t, vs, bp)[0].StatusCode)
	})

	t.Run("empty path", func(t *testing.T) {
		require.Equal(t, ua.StatusBadNothingToDo, callTranslate(t, vs, browsePathTo(objects))[0].StatusCode)
		bp := &ua.BrowsePath{StartingNode: objects}
		require.Equal(t, ua.StatusBadNothingToDo, callTranslate(t, vs, bp)[0].StatusCode)
	})

	t.Run("an element without a target name", func(t *testing.T) {
		for _, name := range []*ua.QualifiedName{nil, {}, {NamespaceIndex: 1}} {
			last := browsePathTo(objects, "folder", "leaf")
			last.RelativePath.Elements[1].TargetName = name
			require.Equal(t, ua.StatusBadBrowseNameInvalid, callTranslate(t, vs, last)[0].StatusCode)

			first := browsePathTo(objects, "folder", "leaf")
			first.RelativePath.Elements[0].TargetName = name
			require.Equal(t, ua.StatusBadBrowseNameInvalid, callTranslate(t, vs, first)[0].StatusCode)
		}
	})
}

func TestTranslateBrowsePathsWithoutPathsIsAServiceFault(t *testing.T) {
	vs, _, _, _ := translateTestServer(t)

	resp, err := vs.TranslateBrowsePathsToNodeIDs(nil, &ua.TranslateBrowsePathsToNodeIDsRequest{
		RequestHeader: &ua.RequestHeader{RequestHandle: 7},
	}, 0)
	require.NoError(t, err)
	fault, ok := resp.(*ua.ServiceFault)
	require.True(t, ok, "expected *ua.ServiceFault, got %T", resp)
	require.Equal(t, ua.StatusBadNothingToDo, fault.ResponseHeader.ServiceResult)
	require.Equal(t, uint32(7), fault.ResponseHeader.RequestHandle)
}

// TestTranslateBrowsePathInMapNamespace resolves a tag of a MapNamespace from
// the Objects folder of that namespace. A MapNamespace has no Node objects, so
// the path can only be followed through its Browse.
func TestTranslateBrowsePathInMapNamespace(t *testing.T) {
	vs, objects := mapBrowseTestServer(t, 3)

	bp := &ua.BrowsePath{
		StartingNode: objects,
		RelativePath: &ua.RelativePath{Elements: []*ua.RelativePathElement{{
			ReferenceTypeID: ua.NewNumericNodeID(0, id.HierarchicalReferences),
			IncludeSubtypes: true,
			TargetName:      &ua.QualifiedName{NamespaceIndex: objects.Namespace(), Name: "tag0001"},
		}}},
	}
	result := callTranslate(t, vs, bp)[0]
	require.Equal(t, ua.StatusOK, result.StatusCode)
	require.Len(t, result.Targets, 1)
	require.True(t, result.Targets[0].TargetID.NodeID.Equal(ua.NewStringNodeID(objects.Namespace(), "tag0001")))

	bp.RelativePath.Elements[0].TargetName.Name = "missing"
	require.Equal(t, ua.StatusBadNoMatch, callTranslate(t, vs, bp)[0].StatusCode)
}
