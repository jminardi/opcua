package server

import (
	"testing"

	"github.com/gopcua/opcua/ua"
	"github.com/stretchr/testify/require"
)

func handles(items []*ua.MonitoredItemNotification) []uint32 {
	var h []uint32
	for _, it := range items {
		h = append(h, it.ClientHandle)
	}
	return h
}

// A queued item keeps its place when a newer value replaces it, items leave
// in the order they were first queued, and an item that is queued again
// after it was sent goes to the back.
func TestNotificationQueueOrder(t *testing.T) {
	q := newNotificationQueue()
	val := func(h uint32, v int32) *ua.MonitoredItemNotification {
		return &ua.MonitoredItemNotification{ClientHandle: h, Value: &ua.DataValue{Value: ua.MustVariant(v)}}
	}
	for h := uint32(1); h <= 5; h++ {
		q.Add(val(h, 0))
	}
	q.Add(val(2, 7)) // newer value for an item already queued

	require.Equal(t, 5, q.Len())
	first := q.Peek(3)
	require.Equal(t, []uint32{1, 2, 3}, handles(first))
	require.Equal(t, int32(7), first[1].Value.Value.Value())

	q.Drop(3)
	q.Add(val(1, 9)) // sent already, so it queues behind 4 and 5
	require.Equal(t, []uint32{4, 5, 1}, handles(q.Peek(10)))

	q.Add(val(4, 8))
	require.Equal(t, []uint32{4, 5, 1}, handles(q.Peek(10)))
	require.Equal(t, int32(8), q.Peek(1)[0].Value.Value.Value())

	q.Drop(10)
	require.Equal(t, 0, q.Len())
	q.Add(val(3, 1))
	require.Equal(t, []uint32{3}, handles(q.Peek(10)))
}

// Zero means the client sets no limit, and the server's limit applies to it
// and to a larger request (OPC 10000-4 §5.14.2.2).
func TestRevisedMaxNotifications(t *testing.T) {
	require.Equal(t, uint32(DefaultMaxNotificationsPerPublish), revisedMaxNotifications(0))
	require.Equal(t, uint32(DefaultMaxNotificationsPerPublish), revisedMaxNotifications(1<<31))
	require.Equal(t, uint32(500), revisedMaxNotifications(500))
}
