// Copyright 2018-2026 opcua authors. All rights reserved.
// Use of this source code is governed by a MIT-style license that can be
// found in the LICENSE file.

package server

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/gopcua/opcua/ua"
)

// requireStatusError asserts that a handler answered with the given status
// code and no response.
func requireStatusError(t *testing.T, want ua.StatusCode, respI ua.Response, err error) {
	t.Helper()
	require.Nil(t, respI, "no response expected next to a status code error")
	require.Error(t, err)
	got, ok := err.(ua.StatusCode)
	require.True(t, ok, "expected a ua.StatusCode error, got %T: %v", err, err)
	require.Equal(t, want, got)
}

// Part 4, 5.14.6: Republish answers Bad_MessageNotAvailable when the requested
// message is not in the retransmission queue. The server keeps no such queue,
// so that is the answer for every sequence number of a subscription the
// session owns.
func TestRepublishAnswersBadMessageNotAvailable(t *testing.T) {
	srv, sess, subID, _ := monitoredItemFixture(t)

	respI, err := srv.SubscriptionService.Republish(nil, &ua.RepublishRequest{
		RequestHeader:            &ua.RequestHeader{AuthenticationToken: sess.AuthTokenID},
		SubscriptionID:           subID,
		RetransmitSequenceNumber: 1,
	}, 0)
	requireStatusError(t, ua.StatusBadMessageNotAvailable, respI, err)
}

// Part 4, 5.14.6: Republish answers Bad_SubscriptionIdInvalid for an id that
// names no subscription. A subscription of another session gets the same
// answer.
func TestRepublishRejectsSubscriptionTheSessionDoesNotOwn(t *testing.T) {
	srv, _, subID, _ := monitoredItemFixture(t)
	other := srv.sb.NewSession()

	tests := []struct {
		name  string
		subID uint32
	}{
		{"an id that names no subscription", subID + 1000},
		{"the subscription of another session", subID},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			respI, err := srv.SubscriptionService.Republish(nil, &ua.RepublishRequest{
				RequestHeader:            &ua.RequestHeader{AuthenticationToken: other.AuthTokenID},
				SubscriptionID:           tt.subID,
				RetransmitSequenceNumber: 1,
			}, 0)
			requireStatusError(t, ua.StatusBadSubscriptionIDInvalid, respI, err)
		})
	}
}

func TestRepublishRejectsUnknownSessionToken(t *testing.T) {
	srv, _, subID, _ := monitoredItemFixture(t)

	respI, err := srv.SubscriptionService.Republish(nil, &ua.RepublishRequest{
		RequestHeader:            &ua.RequestHeader{AuthenticationToken: unknownSessionToken},
		SubscriptionID:           subID,
		RetransmitSequenceNumber: 1,
	}, 0)
	requireBadSessionIDInvalid(t, respI, err)
}
