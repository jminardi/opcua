//go:build integration
// +build integration

package uatest2

import (
	"context"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/gopcua/opcua"
	"github.com/gopcua/opcua/id"
	"github.com/gopcua/opcua/server"
	"github.com/gopcua/opcua/ua"
	"github.com/stretchr/testify/require"
)

// OPC 10000-4 §5.14.2.2: maxNotificationsPerPublish is "the maximum number
// of notifications that the Client wishes to receive in a single Publish
// response. A value of zero indicates that there is no limit."

// manyNodes is the number of variables of the test server. The initial
// values of 100,000 items are about 4 MB, twice the 2 MiB a gopcua client
// accepts in one message by default.
const manyNodes = 100_000

// serverLimit is the server's own limit on the notifications in one publish
// response, server.DefaultMaxNotificationsPerPublish. It is repeated here so
// that the test also compiles against a server without that limit.
const serverLimit = 10_000

// startManyNodeServer starts a server with manyNodes String variables named
// v0, v1, ... in a namespace of their own, and returns the server, the
// namespace and the endpoint URL. Each value is 24 characters, so a
// notification for one is about 40 bytes.
func startManyNodeServer(t *testing.T) (*server.Server, *server.NodeNameSpace, string) {
	t.Helper()

	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := l.Addr().(*net.TCPAddr).Port
	require.NoError(t, l.Close())

	s := server.New(
		server.EnableSecurity("None", ua.MessageSecurityModeNone),
		server.EnableAuthMode(ua.UserTokenTypeAnonymous),
		server.EndPoint("127.0.0.1", port),
	)
	root, _ := s.Namespace(0)
	ns := server.NewNodeNameSpace(s, "Many")
	s.AddNamespace(ns)
	obj := ns.Objects()
	root.Objects().AddRef(obj, id.HasComponent, true)
	for i := 0; i < manyNodes; i++ {
		v := ns.AddNewVariableStringNode(fmt.Sprintf("v%d", i), fmt.Sprintf("value-%018d", i))
		obj.AddRef(v, id.HasComponent, true)
	}
	require.NoError(t, s.Start(context.Background()))
	t.Cleanup(func() { s.Close() })

	return s, ns, fmt.Sprintf("opc.tcp://127.0.0.1:%d", port)
}

// The initial values of a subscription to many items all arrive, once each:
// the server splits them over several publish responses by the notification
// count.
func TestPublishStaysWithinTheClientsLimits(t *testing.T) {
	_, ns, addr := startManyNodeServer(t)

	tests := []struct {
		name       string
		maxPerPub  uint32 // the client's maxNotificationsPerPublish, 0 = no limit
		wantMaxPer int    // largest notification count allowed in one publish response
	}{
		{name: "server limit", wantMaxPer: serverLimit},
		{name: "client maxNotificationsPerPublish 500", maxPerPub: 500, wantMaxPer: 500},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			c, err := opcua.NewClient(addr, opcua.SecurityMode(ua.MessageSecurityModeNone))
			require.NoError(t, err)
			require.NoError(t, c.Connect(ctx))
			defer c.Close(ctx)

			notifs := make(chan *opcua.PublishNotificationData, 1024)
			// The publishing interval is long enough for the initial values
			// of many items to queue up for one publish response.
			sub, err := c.Subscribe(ctx, &opcua.SubscriptionParameters{
				Interval:                   2 * time.Second,
				MaxNotificationsPerPublish: tt.maxPerPub,
			}, notifs)
			require.NoError(t, err)
			defer sub.Cancel(ctx)

			for i := 0; i < manyNodes; i += 5000 {
				var reqs []*ua.MonitoredItemCreateRequest
				for j := i; j < i+5000 && j < manyNodes; j++ {
					reqs = append(reqs, opcua.NewMonitoredItemCreateRequestWithDefaults(
						ua.NewStringNodeID(ns.ID(), fmt.Sprintf("v%d", j)), ua.AttributeIDValue, uint32(j)))
				}
				res, err := sub.Monitor(ctx, ua.TimestampsToReturnBoth, reqs...)
				require.NoError(t, err)
				for _, r := range res.Results {
					require.Equal(t, ua.StatusOK, r.StatusCode)
				}
			}

			seen := make(map[uint32]bool, manyNodes)
			deadline := time.After(90 * time.Second)
			publishes, largest := 0, 0
			for len(seen) < manyNodes {
				select {
				case p := <-notifs:
					require.NoError(t, p.Error)
					dc, ok := p.Value.(*ua.DataChangeNotification)
					if !ok {
						continue
					}
					publishes++
					if len(dc.MonitoredItems) > largest {
						largest = len(dc.MonitoredItems)
					}
					for _, it := range dc.MonitoredItems {
						require.False(t, seen[it.ClientHandle], "item %d delivered twice", it.ClientHandle)
						seen[it.ClientHandle] = true
					}
				case <-deadline:
					t.Fatalf("received initial values for %d of %d items in %d publish responses", len(seen), manyNodes, publishes)
				}
			}
			require.LessOrEqual(t, largest, tt.wantMaxPer)
			t.Logf("%d items delivered in %d publish responses, largest %d", manyNodes, publishes, largest)
		})
	}
}
