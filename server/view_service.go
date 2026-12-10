package server

import (
	"encoding/binary"
	"math"
	"slices"
	"time"

	"github.com/gopcua/opcua/id"
	"github.com/gopcua/opcua/ua"
	"github.com/gopcua/opcua/uasc"
)

var (
	hasSubtype = ua.NewNumericNodeID(0, id.HasSubtype)
)

// ViewService implements the View Service Set.
//
// https://reference.opcfoundation.org/Core/Part4/v105/docs/5.8
type ViewService struct {
	srv *Server
}

// Continuation points are stateless: encodeContinuationPoint packs the resume
// offset and the original BrowseDescription, so BrowseNext re-browses the node
// and skips to the offset. The node's references must therefore have a stable
// order across calls.
//
// Format: [offset uint32][maxRefs uint32][encoded BrowseDescription].
func (s *ViewService) encodeContinuationPoint(bd *ua.BrowseDescription, offset, maxRefs uint32) ([]byte, error) {
	bdBytes, err := ua.Encode(bd)
	if err != nil {
		return nil, err
	}
	cp := make([]byte, 8+len(bdBytes))
	binary.LittleEndian.PutUint32(cp[0:4], offset)
	binary.LittleEndian.PutUint32(cp[4:8], maxRefs)
	copy(cp[8:], bdBytes)
	return cp, nil
}

// decodeContinuationPoint decodes a stateless continuation point.
func (s *ViewService) decodeContinuationPoint(cp []byte) (bd *ua.BrowseDescription, offset, maxRefs uint32, err error) {
	if len(cp) < 8 {
		return nil, 0, 0, ua.StatusBadContinuationPointInvalid
	}
	offset = binary.LittleEndian.Uint32(cp[0:4])
	maxRefs = binary.LittleEndian.Uint32(cp[4:8])
	// The server never emits maxRefs == 0; honoring one would page in zero-sized
	// steps and never terminate, so reject it as invalid.
	if maxRefs == 0 {
		return nil, 0, 0, ua.StatusBadContinuationPointInvalid
	}
	bd = new(ua.BrowseDescription)
	if _, err := ua.Decode(cp[8:], bd); err != nil {
		return nil, 0, 0, ua.StatusBadContinuationPointInvalid
	}
	return bd, offset, maxRefs, nil
}

// https://reference.opcfoundation.org/Core/Part4/v105/docs/5.8.2
func (s *ViewService) Browse(sc *uasc.SecureChannel, r ua.Request, reqID uint32) (ua.Response, error) {

	req, err := safeReq[*ua.BrowseRequest](r)
	if err != nil {
		return nil, err
	}
	if s.srv.cfg.logger != nil {
		s.srv.cfg.logger.Debug("=== Browse incoming")
	}

	maxRefs := req.RequestedMaxReferencesPerNode

	resp := &ua.BrowseResponse{
		ResponseHeader: &ua.ResponseHeader{
			Timestamp:          time.Now(),
			RequestHandle:      req.RequestHeader.RequestHandle,
			ServiceResult:      ua.StatusOK,
			ServiceDiagnostics: &ua.DiagnosticInfo{},
			StringTable:        []string{},
			AdditionalHeader:   ua.NewExtensionObject(nil),
		},
		Results: make([]*ua.BrowseResult, len(req.NodesToBrowse)),

		DiagnosticInfos: []*ua.DiagnosticInfo{{}},
	}

	for i, br := range req.NodesToBrowse {
		if s.srv.cfg.logger != nil {
			s.srv.cfg.logger.Debug("    Browse of %s", br.NodeID.String())
		}
		ns, err := s.srv.Namespace(int(br.NodeID.Namespace()))
		if err != nil {
			resp.Results[i] = &ua.BrowseResult{StatusCode: ua.StatusBad}
			continue
		}

		result := ns.Browse(br)

		// Page the result if the client capped references per node.
		if maxRefs > 0 && uint32(len(result.References)) > maxRefs {
			cp, err := s.encodeContinuationPoint(br, maxRefs, maxRefs)
			if err != nil {
				resp.Results[i] = &ua.BrowseResult{StatusCode: ua.StatusBad}
				continue
			}
			result.References = result.References[:maxRefs]
			result.ContinuationPoint = cp
		}

		resp.Results[i] = result
	}

	return resp, nil

}

func suitableRef(srv *Server, desc *ua.BrowseDescription, ref *ua.ReferenceDescription) bool {
	if !suitableDirection(desc.BrowseDirection, ref.IsForward) {
		if srv.cfg.logger != nil {
			srv.cfg.logger.Debug("%v not suitable because of direction", ref)
		}
		return false
	}
	if !suitableRefType(srv, desc.ReferenceTypeID, ref.ReferenceTypeID, desc.IncludeSubtypes) {
		if srv.cfg.logger != nil {
			srv.cfg.logger.Debug("%v not suitable because of ref type", ref)
		}
		return false
	}
	if desc.NodeClassMask > 0 && desc.NodeClassMask&uint32(ref.NodeClass) == 0 {
		if srv.cfg.logger != nil {
			srv.cfg.logger.Debug("%v not suitable because of node class", ref)
		}
		return false
	}
	return true
}

func suitableDirection(bd ua.BrowseDirection, isForward bool) bool {
	switch {
	case bd == ua.BrowseDirectionBoth:
		return true
	case bd == ua.BrowseDirectionForward && isForward:
		return true
	case bd == ua.BrowseDirectionInverse && !isForward:
		return true
	default:
		return false
	}
}

func suitableRefType(srv *Server, ref1, ref2 *ua.NodeID, subtypes bool) bool {
	if ref1.Equal(ua.NewNumericNodeID(0, 0)) {
		// refType is not specified in browse description. Return all types
		return true
	}
	if ref1.Equal(ref2) {
		return true
	}
	if !subtypes {
		return false
	}
	hasRef2Fn := func(nid *ua.NodeID) bool { return nid.Equal(ref2) }
	return slices.ContainsFunc(getSubRefs(srv, ref1), hasRef2Fn)
}

func getSubRefs(srv *Server, nid *ua.NodeID) []*ua.NodeID {
	var refs []*ua.NodeID
	ns, err := srv.Namespace(int(nid.Namespace()))
	if err != nil {
		// TODO: return error
		return nil
	}
	node := ns.Node(nid)
	if node == nil {
		return nil
	}
	for _, ref := range node.refs {
		if ref.ReferenceTypeID.Equal(hasSubtype) && ref.IsForward && ref.NodeID != nil {
			refs = append(refs, ref.NodeID.NodeID)
			refs = append(refs, getSubRefs(srv, ref.NodeID.NodeID)...)
		}
	}
	return refs
}

// https://reference.opcfoundation.org/Core/Part4/v105/docs/5.8.3
func (s *ViewService) BrowseNext(sc *uasc.SecureChannel, r ua.Request, reqID uint32) (ua.Response, error) {
	if s.srv.cfg.logger != nil {
		s.srv.cfg.logger.Debug("Handling %T", r)
	}

	req, err := safeReq[*ua.BrowseNextRequest](r)
	if err != nil {
		return nil, err
	}

	resp := &ua.BrowseNextResponse{
		ResponseHeader: &ua.ResponseHeader{
			Timestamp:          time.Now(),
			RequestHandle:      req.RequestHeader.RequestHandle,
			ServiceResult:      ua.StatusOK,
			ServiceDiagnostics: &ua.DiagnosticInfo{},
			StringTable:        []string{},
			AdditionalHeader:   ua.NewExtensionObject(nil),
		},
		Results:         make([]*ua.BrowseResult, len(req.ContinuationPoints)),
		DiagnosticInfos: []*ua.DiagnosticInfo{},
	}

	for i, cpBytes := range req.ContinuationPoints {
		if req.ReleaseContinuationPoints {
			// Stateless: nothing to release.
			resp.Results[i] = &ua.BrowseResult{StatusCode: ua.StatusOK}
			continue
		}

		bd, offset, maxRefs, err := s.decodeContinuationPoint(cpBytes)
		if err != nil {
			resp.Results[i] = &ua.BrowseResult{StatusCode: ua.StatusBadContinuationPointInvalid}
			continue
		}

		ns, err := s.srv.Namespace(int(bd.NodeID.Namespace()))
		if err != nil {
			resp.Results[i] = &ua.BrowseResult{StatusCode: ua.StatusBad}
			continue
		}

		// Re-browse and skip to offset
		result := ns.Browse(bd)
		if uint32(len(result.References)) <= offset {
			// No more results
			resp.Results[i] = &ua.BrowseResult{StatusCode: ua.StatusOK}
			continue
		}

		remaining := result.References[offset:]

		if uint32(len(remaining)) > maxRefs {
			cp, err := s.encodeContinuationPoint(bd, offset+maxRefs, maxRefs)
			if err != nil {
				resp.Results[i] = &ua.BrowseResult{StatusCode: ua.StatusBad}
				continue
			}
			resp.Results[i] = &ua.BrowseResult{
				StatusCode:        ua.StatusOK,
				ContinuationPoint: cp,
				References:        remaining[:maxRefs],
			}
		} else {
			resp.Results[i] = &ua.BrowseResult{
				StatusCode: ua.StatusOK,
				References: remaining,
			}
		}
	}

	return resp, nil
}

// https://reference.opcfoundation.org/Core/Part4/v105/docs/5.9.4
func (s *ViewService) TranslateBrowsePathsToNodeIDs(sc *uasc.SecureChannel, r ua.Request, reqID uint32) (ua.Response, error) {
	if s.srv.cfg.logger != nil {
		s.srv.cfg.logger.Debug("Handling %T", r)
	}

	req, err := safeReq[*ua.TranslateBrowsePathsToNodeIDsRequest](r)
	if err != nil {
		return nil, err
	}

	// An empty list is a service-level error (OPC 10000-4 5.9.4.3).
	if len(req.BrowsePaths) == 0 {
		return &ua.ServiceFault{
			ResponseHeader: responseHeader(req.RequestHeader.RequestHandle, ua.StatusBadNothingToDo),
		}, nil
	}

	results := make([]*ua.BrowsePathResult, len(req.BrowsePaths))
	for i, bp := range req.BrowsePaths {
		results[i] = s.translateBrowsePath(bp)
	}

	return &ua.TranslateBrowsePathsToNodeIDsResponse{
		ResponseHeader: responseHeader(req.RequestHeader.RequestHandle, ua.StatusOK),
		Results:        results,
	}, nil
}

// translateBrowsePath follows one RelativePath from its starting node and
// returns the nodes it ends on (OPC 10000-4 5.9.4.2).
//
// Each element is resolved through the Browse of the namespace that owns the
// node, so the walk sees the references a client sees when it browses, in
// every kind of namespace. A reference matches an element when Browse returns
// it for the element's reference type, subtype flag and direction, and its
// BrowseName equals the element's TargetName.
func (s *ViewService) translateBrowsePath(bp *ua.BrowsePath) *ua.BrowsePathResult {
	if bp == nil || bp.StartingNode == nil {
		return &ua.BrowsePathResult{StatusCode: ua.StatusBadNodeIDInvalid}
	}
	if bp.RelativePath == nil || len(bp.RelativePath.Elements) == 0 {
		return &ua.BrowsePathResult{StatusCode: ua.StatusBadNothingToDo}
	}
	// RelativePath lets the last element leave TargetName empty, but this
	// service does not: every element needs one.
	for _, elem := range bp.RelativePath.Elements {
		if elem == nil || elem.TargetName == nil || elem.TargetName.Name == "" {
			return &ua.BrowsePathResult{StatusCode: ua.StatusBadBrowseNameInvalid}
		}
	}

	// One element can match several targets, so the walk carries a set of
	// nodes from one element to the next.
	frontier := []*ua.NodeID{bp.StartingNode}

	for i, elem := range bp.RelativePath.Elements {
		bd := &ua.BrowseDescription{
			BrowseDirection: ua.BrowseDirectionForward,
			// A null ReferenceTypeID follows every reference type.
			ReferenceTypeID: ua.NewTwoByteNodeID(0),
			IncludeSubtypes: elem.IncludeSubtypes,
			ResultMask:      uint32(ua.BrowseResultMaskAll),
		}
		if elem.IsInverse {
			bd.BrowseDirection = ua.BrowseDirectionInverse
		}
		if elem.ReferenceTypeID != nil {
			bd.ReferenceTypeID = elem.ReferenceTypeID
		}

		var next []*ua.NodeID
		// A node that several references reach is followed once. Otherwise the
		// result repeats a target once for every route to it.
		seen := make(map[string]bool)
		for _, nid := range frontier {
			var res *ua.BrowseResult
			if ns, err := s.srv.Namespace(int(nid.Namespace())); err == nil {
				d := *bd
				d.NodeID = nid
				res = ns.Browse(&d)
			}
			if i == 0 {
				// The first element browses the starting node, so a failure
				// here is the status of the starting node.
				if res == nil {
					return &ua.BrowsePathResult{StatusCode: ua.StatusBadNodeIDUnknown}
				}
				if res.StatusCode != ua.StatusGood {
					return &ua.BrowsePathResult{StatusCode: res.StatusCode}
				}
			}
			if res == nil {
				continue
			}
			for _, ref := range res.References {
				if ref == nil || ref.NodeID == nil || ref.NodeID.NodeID == nil || ref.BrowseName == nil {
					continue
				}
				if ref.BrowseName.Name != elem.TargetName.Name ||
					ref.BrowseName.NamespaceIndex != elem.TargetName.NamespaceIndex {
					continue
				}
				target := ref.NodeID.NodeID
				if key := target.String(); !seen[key] {
					seen[key] = true
					next = append(next, target)
				}
			}
		}

		if len(next) == 0 {
			return &ua.BrowsePathResult{StatusCode: ua.StatusBadNoMatch}
		}
		frontier = next
	}

	// The maximum Index value marks a target for which every element of the
	// path was processed.
	targets := make([]*ua.BrowsePathTarget, 0, len(frontier))
	for _, nid := range frontier {
		targets = append(targets, &ua.BrowsePathTarget{
			TargetID:           ua.NewExpandedNodeID(nid, "", 0),
			RemainingPathIndex: math.MaxUint32,
		})
	}
	return &ua.BrowsePathResult{StatusCode: ua.StatusOK, Targets: targets}
}

// https://reference.opcfoundation.org/Core/Part4/v105/docs/5.8.5
func (s *ViewService) RegisterNodes(sc *uasc.SecureChannel, r ua.Request, reqID uint32) (ua.Response, error) {
	if s.srv.cfg.logger != nil {
		s.srv.cfg.logger.Debug("Handling %T", r)
	}

	req, err := safeReq[*ua.RegisterNodesRequest](r)
	if err != nil {
		return nil, err
	}

	// RegisterNodes is only an optimization hint. A server may legally return
	// the same NodeIds it was given (Part 4, 5.8.5), so we treat it as the
	// identity. This unblocks clients (e.g. telegraf) that call RegisterNodes
	// on every connect and otherwise fail on BadServiceUnsupported.
	return &ua.RegisterNodesResponse{
		ResponseHeader:    responseHeader(req.RequestHeader.RequestHandle, ua.StatusOK),
		RegisteredNodeIDs: req.NodesToRegister,
	}, nil
}

// https://reference.opcfoundation.org/Core/Part4/v105/docs/5.8.6
func (s *ViewService) UnregisterNodes(sc *uasc.SecureChannel, r ua.Request, reqID uint32) (ua.Response, error) {
	if s.srv.cfg.logger != nil {
		s.srv.cfg.logger.Debug("Handling %T", r)
	}

	req, err := safeReq[*ua.UnregisterNodesRequest](r)
	if err != nil {
		return nil, err
	}

	// Identity RegisterNodes keeps no per-node state, so there is nothing to
	// release here (Part 4, 5.8.6).
	return &ua.UnregisterNodesResponse{
		ResponseHeader: responseHeader(req.RequestHeader.RequestHandle, ua.StatusOK),
	}, nil
}
