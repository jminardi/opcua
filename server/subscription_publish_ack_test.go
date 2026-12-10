// Copyright 2018-2026 opcua authors. All rights reserved.
// Use of this source code is governed by a MIT-style license that can be
// found in the LICENSE file.

package server

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/gopcua/opcua"
	"github.com/gopcua/opcua/ua"
)

// Part 4, 5.14.5: the Results of a PublishResponse hold one StatusCode for
// each SubscriptionAcknowledgement of the request, in the same order.
//
// The test drives the server over the wire with requests it builds itself,
// so that no client publish loop adds acknowledgements of its own. It reads
// one response from each of the two places that answer a Publish request:
// the notification message and the keep-alive.
func TestPublishResponseAnswersEveryAcknowledgement(t *testing.T) {
	srv, endpoint, node := startTestServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	c, err := opcua.NewClient(endpoint,
		opcua.SecurityMode(ua.MessageSecurityModeNone),
		opcua.AutoReconnect(false),
	)
	require.NoError(t, err)
	require.NoError(t, c.Connect(ctx))
	defer c.Close(ctx)

	var sub *ua.CreateSubscriptionResponse
	err = c.Send(ctx, &ua.CreateSubscriptionRequest{
		RequestedPublishingInterval: 20,
		RequestedLifetimeCount:      10000,
		RequestedMaxKeepAliveCount:  1,
		PublishingEnabled:           true,
	}, func(v ua.Response) error {
		r, ok := v.(*ua.CreateSubscriptionResponse)
		if !ok {
			return fmt.Errorf("expected *ua.CreateSubscriptionResponse, got %T", v)
		}
		sub = r
		return nil
	})
	require.NoError(t, err)

	var items *ua.CreateMonitoredItemsResponse
	err = c.Send(ctx, &ua.CreateMonitoredItemsRequest{
		SubscriptionID:     sub.SubscriptionID,
		TimestampsToReturn: ua.TimestampsToReturnBoth,
		ItemsToCreate: []*ua.MonitoredItemCreateRequest{
			opcua.NewMonitoredItemCreateRequestWithDefaults(node.ID(), ua.AttributeIDValue, 1),
		},
	}, func(v ua.Response) error {
		r, ok := v.(*ua.CreateMonitoredItemsResponse)
		if !ok {
			return fmt.Errorf("expected *ua.CreateMonitoredItemsResponse, got %T", v)
		}
		items = r
		return nil
	})
	require.NoError(t, err)
	require.Len(t, items.Results, 1)
	require.Equal(t, ua.StatusOK, items.Results[0].StatusCode)

	publish := func(acks ...*ua.SubscriptionAcknowledgement) *ua.PublishResponse {
		t.Helper()
		if acks == nil {
			acks = []*ua.SubscriptionAcknowledgement{}
		}
		var pr *ua.PublishResponse
		err := c.Send(ctx, &ua.PublishRequest{SubscriptionAcknowledgements: acks}, func(v ua.Response) error {
			r, ok := v.(*ua.PublishResponse)
			if !ok {
				return fmt.Errorf("expected *ua.PublishResponse, got %T", v)
			}
			pr = r
			return nil
		})
		require.NoError(t, err)
		require.Equal(t, ua.StatusOK, pr.ResponseHeader.ServiceResult)
		return pr
	}
	ack := func(seq uint32) *ua.SubscriptionAcknowledgement {
		return &ua.SubscriptionAcknowledgement{SubscriptionID: sub.SubscriptionID, SequenceNumber: seq}
	}
	requireAllGood := func(pr *ua.PublishResponse, n int) {
		t.Helper()
		require.Len(t, pr.Results, n, "one result for each acknowledgement")
		for i, r := range pr.Results {
			require.Equal(t, ua.StatusOK, r, "result %d", i)
		}
	}

	// The first response carries the initial value of the monitored item. The
	// request acknowledges nothing, so its Results are empty.
	first := publish()
	require.Len(t, first.NotificationMessage.NotificationData, 1, "the first response must be a notification message")
	requireAllGood(first, 0)

	// Nothing has changed since, so the next response is a keep-alive. The
	// second acknowledgement names a sequence number the server never sent,
	// which the server cannot tell from one that it did.
	keepAlive := publish(ack(first.NotificationMessage.SequenceNumber), ack(first.NotificationMessage.SequenceNumber+1000))
	require.Empty(t, keepAlive.NotificationMessage.NotificationData, "the second response must be a keep-alive")
	requireAllGood(keepAlive, 2)

	// A new value makes the next response a notification message again.
	dv := &ua.DataValue{
		EncodingMask: ua.DataValueValue,
		Value:        ua.MustVariant(int32(2)),
	}
	require.NoError(t, node.SetAttribute(ua.AttributeIDValue, dv))
	srv.ChangeNotification(node.ID())
	data := publish(ack(first.NotificationMessage.SequenceNumber))
	require.Len(t, data.NotificationMessage.NotificationData, 1, "the third response must be a notification message")
	requireAllGood(data, 1)
}
