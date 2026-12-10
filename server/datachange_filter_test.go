package server

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/gopcua/opcua/id"
	"github.com/gopcua/opcua/ua"
)

// OPC 10000-4 §7.22.2: the DataChangeFilter of a monitored item decides
// which samples of the Value are reported. Without a filter the item reports
// a change of status or value.

const filterTestSubID = 42

// dataChangeFilterFixture returns a server with one Int32 variable and a
// session that owns a subscription. The subscription's background task is
// not started, so the test reads NotifyChannel itself and sees exactly the
// notifications the monitored item service queued.
func dataChangeFilterFixture(t *testing.T) (*Server, *NodeNameSpace, *session, *ua.NodeID) {
	t.Helper()

	srv := New()
	srv.initHandlers()

	ns := NewNodeNameSpace(srv, "filter-test")
	v := ns.AddNewVariableStringNode("value", int32(5))
	ns.Objects().AddRef(v, id.HasComponent, true)

	sess := srv.sb.NewSession()
	sub := NewSubscription()
	sub.Session = sess
	sub.ID = filterTestSubID
	srv.SubscriptionService.Mu.Lock()
	srv.SubscriptionService.Subs[sub.ID] = sub
	srv.SubscriptionService.Mu.Unlock()

	return srv, ns, sess, ua.NewStringNodeID(ns.ID(), "value")
}

// createFilteredItem creates a monitored item on attribute of nodeID with
// the given filter, or with none when filter is nil.
func createFilteredItem(t *testing.T, srv *Server, sess *session, nodeID *ua.NodeID, attribute ua.AttributeID, filter interface{}) *ua.MonitoredItemCreateResult {
	t.Helper()
	params := &ua.MonitoringParameters{ClientHandle: 7}
	if filter != nil {
		params.Filter = ua.NewExtensionObject(filter)
	}
	respI, err := srv.MonitoredItemService.CreateMonitoredItems(nil, &ua.CreateMonitoredItemsRequest{
		RequestHeader:  &ua.RequestHeader{AuthenticationToken: sess.AuthTokenID},
		SubscriptionID: filterTestSubID,
		ItemsToCreate: []*ua.MonitoredItemCreateRequest{{
			ItemToMonitor:       &ua.ReadValueID{NodeID: nodeID, AttributeID: attribute},
			RequestedParameters: params,
		}},
	}, 0)
	require.NoError(t, err)
	resp, ok := respI.(*ua.CreateMonitoredItemsResponse)
	require.True(t, ok, "expected *ua.CreateMonitoredItemsResponse, got %T", respI)
	require.Len(t, resp.Results, 1)
	return resp.Results[0]
}

// createValueItem creates a monitored item on the Value of nodeID, requires
// that the server accepted it, and discards the notification that carries
// the item's initial value.
func createValueItem(t *testing.T, srv *Server, sess *session, nodeID *ua.NodeID, filter interface{}) {
	t.Helper()
	res := createFilteredItem(t, srv, sess, nodeID, ua.AttributeIDValue, filter)
	require.Equal(t, ua.StatusOK, res.StatusCode)

	sub := srv.SubscriptionService.Subs[filterTestSubID]
	require.Eventually(t, func() bool {
		select {
		case <-sub.NotifyChannel:
			return true
		default:
			return false
		}
	}, time.Second, time.Millisecond, "a new item must be sent the current value")
}

// notified writes dv to the node and returns whether the subscription was
// queued a notification for it.
func notified(t *testing.T, srv *Server, ns *NodeNameSpace, nodeID *ua.NodeID, dv *ua.DataValue) bool {
	t.Helper()
	sub := srv.SubscriptionService.Subs[filterTestSubID]
	require.NoError(t, ns.Node(nodeID).SetAttribute(ua.AttributeIDValue, dv))
	srv.MonitoredItemService.ChangeNotification(nodeID)
	select {
	case <-sub.NotifyChannel:
		return true
	default:
		return false
	}
}

func filterTestValue(v interface{}, status ua.StatusCode, ts time.Time) *ua.DataValue {
	return &ua.DataValue{
		Value:           ua.MustVariant(v),
		Status:          status,
		SourceTimestamp: ts,
		EncodingMask:    ua.DataValueValue | ua.DataValueStatusCode | ua.DataValueSourceTimestamp,
	}
}

var filterTestTime = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// Without a filter an item reports a change of status or value, and not a
// write that changes only the source timestamp.
func TestDataChangeFilterDefaultReportsStatusOrValueChanges(t *testing.T) {
	srv, ns, sess, node := dataChangeFilterFixture(t)
	createValueItem(t, srv, sess, node, nil)

	t0 := filterTestTime
	require.True(t, notified(t, srv, ns, node, filterTestValue(int32(6), ua.StatusOK, t0)), "new value")
	require.False(t, notified(t, srv, ns, node, filterTestValue(int32(6), ua.StatusOK, t0.Add(time.Second))), "same value, newer timestamp")
	require.True(t, notified(t, srv, ns, node, filterTestValue(int32(6), ua.StatusBadNoCommunication, t0.Add(2*time.Second))), "status change")
	require.False(t, notified(t, srv, ns, node, filterTestValue(int32(6), ua.StatusBadNoCommunication, t0.Add(3*time.Second))), "unchanged")
}

// Each trigger reports the changes it names. A change of status is reported
// under every trigger.
func TestDataChangeFilterTriggers(t *testing.T) {
	t0 := filterTestTime
	for _, tt := range []struct {
		name              string
		trigger           ua.DataChangeTrigger
		valueOnly, tsOnly bool
	}{
		{"Status", ua.DataChangeTriggerStatus, false, false},
		{"StatusValue", ua.DataChangeTriggerStatusValue, true, false},
		{"StatusValueTimestamp", ua.DataChangeTriggerStatusValueTimestamp, true, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			srv, ns, sess, node := dataChangeFilterFixture(t)
			createValueItem(t, srv, sess, node, &ua.DataChangeFilter{Trigger: tt.trigger})
			// A status change is reported under every trigger, so it sets a
			// common baseline.
			require.True(t, notified(t, srv, ns, node, filterTestValue(int32(1), ua.StatusUncertain, t0)))

			require.Equal(t, tt.valueOnly, notified(t, srv, ns, node, filterTestValue(int32(2), ua.StatusUncertain, t0)), "value change")
			require.Equal(t, tt.tsOnly, notified(t, srv, ns, node, filterTestValue(int32(2), ua.StatusUncertain, t0.Add(time.Second))), "timestamp change")
			require.True(t, notified(t, srv, ns, node, filterTestValue(int32(2), ua.StatusOK, t0.Add(time.Second))), "status change")
		})
	}
}

// An absolute deadband suppresses a change that does not exceed it, measured
// from the value last queued and not from the value last written.
func TestDataChangeFilterAbsoluteDeadband(t *testing.T) {
	srv, ns, sess, node := dataChangeFilterFixture(t)
	createValueItem(t, srv, sess, node, &ua.DataChangeFilter{
		Trigger:       ua.DataChangeTriggerStatusValue,
		DeadbandType:  uint32(ua.DeadbandTypeAbsolute),
		DeadbandValue: 5,
	})

	t0 := filterTestTime
	require.True(t, notified(t, srv, ns, node, filterTestValue(int32(100), ua.StatusOK, t0)))
	require.False(t, notified(t, srv, ns, node, filterTestValue(int32(104), ua.StatusOK, t0)), "within the deadband")
	require.False(t, notified(t, srv, ns, node, filterTestValue(int32(105), ua.StatusOK, t0)), "a change equal to the deadband does not exceed it")
	require.True(t, notified(t, srv, ns, node, filterTestValue(int32(106), ua.StatusOK, t0)), "exceeds the deadband")
	require.False(t, notified(t, srv, ns, node, filterTestValue(int32(110), ua.StatusOK, t0)), "4 from the value last queued")
	require.True(t, notified(t, srv, ns, node, filterTestValue(int32(112), ua.StatusOK, t0)), "6 from the value last queued")
	require.True(t, notified(t, srv, ns, node, filterTestValue(int32(112), ua.StatusUncertain, t0)), "the deadband does not apply to a status change")
}

// An array is reported when one element exceeds the deadband or when its
// length changes.
func TestDataChangeFilterAbsoluteDeadbandOnArray(t *testing.T) {
	srv, ns, sess, node := dataChangeFilterFixture(t)
	createValueItem(t, srv, sess, node, &ua.DataChangeFilter{
		Trigger:       ua.DataChangeTriggerStatusValue,
		DeadbandType:  uint32(ua.DeadbandTypeAbsolute),
		DeadbandValue: 5,
	})

	t0 := filterTestTime
	require.True(t, notified(t, srv, ns, node, filterTestValue([]float64{10, 20}, ua.StatusOK, t0)))
	require.False(t, notified(t, srv, ns, node, filterTestValue([]float64{12, 24}, ua.StatusOK, t0)), "every element within the deadband")
	require.True(t, notified(t, srv, ns, node, filterTestValue([]float64{12, 26}, ua.StatusOK, t0)), "one element exceeds the deadband")
	require.True(t, notified(t, srv, ns, node, filterTestValue([]float64{12, 26, 0}, ua.StatusOK, t0)), "the length changed")
}

// A filter the server cannot apply refuses the item.
func TestDataChangeFilterRefusesWhatItCannotApply(t *testing.T) {
	srv, _, sess, node := dataChangeFilterFixture(t)

	for _, tt := range []struct {
		name      string
		attribute ua.AttributeID
		filter    interface{}
		expected  ua.StatusCode
	}{
		{
			name:      "percent deadband",
			attribute: ua.AttributeIDValue,
			filter:    &ua.DataChangeFilter{Trigger: ua.DataChangeTriggerStatusValue, DeadbandType: uint32(ua.DeadbandTypePercent), DeadbandValue: 1},
			expected:  ua.StatusBadMonitoredItemFilterUnsupported,
		},
		{
			name:      "negative deadband",
			attribute: ua.AttributeIDValue,
			filter:    &ua.DataChangeFilter{Trigger: ua.DataChangeTriggerStatusValue, DeadbandType: uint32(ua.DeadbandTypeAbsolute), DeadbandValue: -1},
			expected:  ua.StatusBadMonitoredItemFilterInvalid,
		},
		{
			name:      "unknown deadband type",
			attribute: ua.AttributeIDValue,
			filter:    &ua.DataChangeFilter{Trigger: ua.DataChangeTriggerStatusValue, DeadbandType: 3},
			expected:  ua.StatusBadMonitoredItemFilterInvalid,
		},
		{
			name:      "unknown trigger",
			attribute: ua.AttributeIDValue,
			filter:    &ua.DataChangeFilter{Trigger: ua.DataChangeTriggerStatusValueTimestamp + 1},
			expected:  ua.StatusBadMonitoredItemFilterInvalid,
		},
		{
			name:      "event filter",
			attribute: ua.AttributeIDValue,
			filter:    &ua.EventFilter{},
			expected:  ua.StatusBadMonitoredItemFilterUnsupported,
		},
		{
			name:      "data change filter on another attribute",
			attribute: ua.AttributeIDDisplayName,
			filter:    &ua.DataChangeFilter{Trigger: ua.DataChangeTriggerStatusValue},
			expected:  ua.StatusBadFilterNotAllowed,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			res := createFilteredItem(t, srv, sess, node, tt.attribute, tt.filter)
			require.Equal(t, tt.expected, res.StatusCode)
			require.Zero(t, res.MonitoredItemID)
		})
	}

	srv.MonitoredItemService.Mu.Lock()
	defer srv.MonitoredItemService.Mu.Unlock()
	require.Empty(t, srv.MonitoredItemService.Items, "a refused item must not be created")
}

// A source that reports a Bad status publishes no value. The change to Bad
// and the change back are both reported.
func TestDataChangeFilterBadWithoutValue(t *testing.T) {
	srv, ns, sess, node := dataChangeFilterFixture(t)
	createValueItem(t, srv, sess, node, nil)

	t0 := filterTestTime
	bad := func(ts time.Time) *ua.DataValue {
		return &ua.DataValue{
			Status:          ua.StatusBadNoCommunication,
			SourceTimestamp: ts,
			EncodingMask:    ua.DataValueStatusCode | ua.DataValueSourceTimestamp,
		}
	}
	require.True(t, notified(t, srv, ns, node, bad(t0)))
	require.False(t, notified(t, srv, ns, node, bad(t0.Add(time.Second))))
	require.True(t, notified(t, srv, ns, node, filterTestValue(int32(3), ua.StatusOK, t0.Add(2*time.Second))))
}

// An item on an attribute other than Value reports every write.
func TestDataChangeFilterDoesNotApplyToOtherAttributes(t *testing.T) {
	srv, _, sess, node := dataChangeFilterFixture(t)
	res := createFilteredItem(t, srv, sess, node, ua.AttributeIDDisplayName, nil)
	require.Equal(t, ua.StatusOK, res.StatusCode)

	sub := srv.SubscriptionService.Subs[filterTestSubID]
	require.Eventually(t, func() bool {
		select {
		case <-sub.NotifyChannel:
			return true
		default:
			return false
		}
	}, time.Second, time.Millisecond, "a new item must be sent the current value")

	for i := 0; i < 2; i++ {
		srv.MonitoredItemService.ChangeNotification(node)
		select {
		case <-sub.NotifyChannel:
		default:
			t.Fatalf("write %d was not reported", i+1)
		}
	}
}
