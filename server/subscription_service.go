package server

import (
	"context"
	"errors"
	"math"
	"sync"
	"time"

	"github.com/gopcua/opcua/ua"
	"github.com/gopcua/opcua/uasc"
)

const (
	// fastest publishing interval the server supports, in ms
	minPublishingInterval = 1.0
	// slowest publishing interval the server supports, in ms
	maxPublishingInterval = float64(math.MaxInt64 / int64(time.Millisecond))
)

// revisePublishingInterval returns the publishing interval the server will
// use, in ms. Values the publishing ticker cannot represent (0, negative,
// NaN, sub-ms, overflow) are revised to the nearest supported interval; see
// OPC 10000-4 §5.14.2.2.
func revisePublishingInterval(requested float64) float64 {
	if math.IsNaN(requested) || requested < minPublishingInterval {
		return minPublishingInterval
	}
	if requested > maxPublishingInterval {
		return maxPublishingInterval
	}
	return requested
}

// SubscriptionService implements the Subscription Service Set.
//
// https://reference.opcfoundation.org/Core/Part4/v105/docs/5.13
type SubscriptionService struct {
	srv *Server
	// pub sub stuff
	Mu   sync.Mutex
	Subs map[uint32]*Subscription

	// id is the last subscription id handed out. OPC 10000-4 §5.14.2
	// requires the SubscriptionId to be unique on the server, so the
	// counter only grows and an id is never handed out twice.
	id uint32
}

// get rid of all references to a subscription and all monitored items that are pointed at this subscription.
func (s *SubscriptionService) DeleteSubscription(id uint32) {
	s.deleteSubscription(id, nil)
}

// deleteSubscription removes the subscription registered under id together
// with its monitored items. A subscription that removes itself passes its own
// pointer and is then only removed while it is still the one registered
// under id, so its expiry cannot take a newer subscription with it
// (OPC 10000-4 §5.14.2).
func (s *SubscriptionService) deleteSubscription(id uint32, sub *Subscription) {
	s.Mu.Lock()
	defer s.Mu.Unlock()

	cur, ok := s.Subs[id]
	if !ok || (sub != nil && cur != sub) {
		return
	}
	if cur != nil {
		cur.Mu.Lock()
		if cur.running {
			cur.running = false
			close(cur.shutdown)
		}
		cur.Mu.Unlock()
	}

	delete(s.Subs, id)

	// ask the monitored item service to purge out any items that use this subscription
	s.srv.MonitoredItemService.DeleteSub(id)

}

// nextID returns the next free subscription id. Callers hold s.Mu.
// OPC 10000-4 §5.14.2: the SubscriptionId is unique on the server, so the
// counter only grows; 0 is never handed out and, should the counter wrap,
// so is any id that is still in use.
func (s *SubscriptionService) nextID() uint32 {
	for {
		s.id++
		if s.id == 0 {
			s.id = 1
		}
		if _, ok := s.Subs[s.id]; !ok {
			return s.id
		}
	}
}

// hasSubscriptions reports whether the session owns at least one subscription.
func (s *SubscriptionService) hasSubscriptions(session *session) bool {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	for _, sub := range s.Subs {
		if sub.Session == session {
			return true
		}
	}
	return false
}

// https://reference.opcfoundation.org/Core/Part4/v105/docs/5.13.2
func (s *SubscriptionService) CreateSubscription(sc *uasc.SecureChannel, r ua.Request, reqID uint32) (ua.Response, error) {
	if s.srv.cfg.logger != nil {
		s.srv.cfg.logger.Debug("Handling %T", r)
	}

	req, err := safeReq[*ua.CreateSubscriptionRequest](r)
	if err != nil {
		return nil, err
	}

	s.Mu.Lock()
	defer s.Mu.Unlock()

	// Part 4 §7.32: the authenticationToken must name an existing session.
	session := s.srv.Session(r.Header())
	if session == nil {
		return nil, ua.StatusBadSessionIDInvalid
	}

	newsubid := s.nextID()

	if s.srv.cfg.logger != nil {
		s.srv.cfg.logger.Info("New Sub %d for %v", newsubid, sc.RemoteAddr())
	}

	sub := NewSubscription()
	sub.srv = s
	sub.Session = session
	sub.Channel = sc
	sub.ID = newsubid
	sub.RevisedPublishingInterval = revisePublishingInterval(req.RequestedPublishingInterval)
	sub.RevisedLifetimeCount = req.RequestedLifetimeCount
	sub.RevisedMaxKeepAliveCount = req.RequestedMaxKeepAliveCount
	sub.MaxNotificationsPerPublish = revisedMaxNotifications(req.MaxNotificationsPerPublish)

	s.Subs[newsubid] = sub
	sub.running = true
	sub.Start()

	resp := &ua.CreateSubscriptionResponse{
		ResponseHeader: &ua.ResponseHeader{
			Timestamp:          time.Now(),
			RequestHandle:      req.RequestHeader.RequestHandle,
			ServiceResult:      ua.StatusOK,
			ServiceDiagnostics: &ua.DiagnosticInfo{},
			StringTable:        []string{},
			AdditionalHeader:   ua.NewExtensionObject(nil),
		},
		SubscriptionID:            uint32(newsubid),
		RevisedPublishingInterval: sub.RevisedPublishingInterval,
		RevisedLifetimeCount:      req.RequestedLifetimeCount,
		RevisedMaxKeepAliveCount:  req.RequestedMaxKeepAliveCount,
	}
	return resp, nil
}

// https://reference.opcfoundation.org/Core/Part4/v105/docs/5.13.3
func (s *SubscriptionService) ModifySubscription(sc *uasc.SecureChannel, r ua.Request, reqID uint32) (ua.Response, error) {
	if s.srv.cfg.logger != nil {
		s.srv.cfg.logger.Debug("Handling %T", r)
	}

	req, err := safeReq[*ua.ModifySubscriptionRequest](r)
	if err != nil {
		return nil, err
	}

	// When this gets implemented, be sure to check the subscription session vs the request session!

	return serviceUnsupported(req.RequestHeader), nil
}

// https://reference.opcfoundation.org/Core/Part4/v105/docs/5.13.4
func (s *SubscriptionService) SetPublishingMode(sc *uasc.SecureChannel, r ua.Request, reqID uint32) (ua.Response, error) {
	if s.srv.cfg.logger != nil {
		s.srv.cfg.logger.Debug("Handling %T", r)
	}

	req, err := safeReq[*ua.SetPublishingModeRequest](r)
	if err != nil {
		return nil, err
	}
	// When this gets implemented, be sure to check the subscription session vs the request session!
	return serviceUnsupported(req.RequestHeader), nil
}

// https://reference.opcfoundation.org/Core/Part4/v105/docs/5.13.5
func (s *SubscriptionService) Publish(sc *uasc.SecureChannel, r ua.Request, reqID uint32) (ua.Response, error) {
	if s.srv.cfg.logger != nil {
		s.srv.cfg.logger.Debug("Raw Publish req")
	}

	req, err := safeReq[*ua.PublishRequest](r)
	if err != nil {
		if s.srv.cfg.logger != nil {
			s.srv.cfg.logger.Error("ERROR: bad PublishRequest Struct")
		}
		return nil, err
	}

	session := s.srv.Session(req.RequestHeader)

	if session == nil {
		response := &ua.PublishResponse{
			ResponseHeader: &ua.ResponseHeader{
				Timestamp:          time.Now(),
				RequestHandle:      req.RequestHeader.RequestHandle,
				ServiceResult:      ua.StatusBadSessionIDInvalid,
				ServiceDiagnostics: &ua.DiagnosticInfo{},
				StringTable:        []string{},
				AdditionalHeader:   ua.NewExtensionObject(nil),
			},
			SubscriptionID:           0,
			MoreNotifications:        false,
			NotificationMessage:      &ua.NotificationMessage{NotificationData: []*ua.ExtensionObject{}},
			AvailableSequenceNumbers: []uint32{}, // an empty array indicates taht we don't support retransmission of messages
			Results:                  []ua.StatusCode{},
			DiagnosticInfos:          []*ua.DiagnosticInfo{},
		}

		return response, nil
	}

	// Part 4, 5.14.5: a session without subscriptions gets Bad_NoSubscription
	// right away. Queueing the request would leave the client waiting forever.
	if !s.hasSubscriptions(session) {
		return &ua.PublishResponse{
			ResponseHeader:           responseHeader(req.RequestHeader.RequestHandle, ua.StatusBadNoSubscription),
			NotificationMessage:      &ua.NotificationMessage{NotificationData: []*ua.ExtensionObject{}},
			AvailableSequenceNumbers: []uint32{},
			Results:                  []ua.StatusCode{},
			DiagnosticInfos:          []*ua.DiagnosticInfo{},
		}, nil
	}

	select {
	case session.PublishRequests <- PubReq{Req: req, ID: reqID, Channel: sc}:
	default:
		if s.srv.cfg.logger != nil {
			s.srv.cfg.logger.Warn("Too many publish reqs.")
		}
	}

	// per opcua spec, we don't respond now.  When data is available on the subscription,
	// the Subscription will respond in the background.
	return nil, nil
}

// https://reference.opcfoundation.org/Core/Part4/v105/docs/5.13.6
func (s *SubscriptionService) Republish(sc *uasc.SecureChannel, r ua.Request, reqID uint32) (ua.Response, error) {
	if s.srv.cfg.logger != nil {
		s.srv.cfg.logger.Debug("Handling %T", r)
	}

	req, err := safeReq[*ua.RepublishRequest](r)
	if err != nil {
		return nil, err
	}
	return serviceUnsupported(req.RequestHeader), nil
}

// https://reference.opcfoundation.org/Core/Part4/v105/docs/5.13.7
func (s *SubscriptionService) TransferSubscriptions(sc *uasc.SecureChannel, r ua.Request, reqID uint32) (ua.Response, error) {
	if s.srv.cfg.logger != nil {
		s.srv.cfg.logger.Debug("Handling %T", r)
	}

	req, err := safeReq[*ua.TransferSubscriptionsRequest](r)
	if err != nil {
		return nil, err
	}
	// When this gets implemented, be sure to check the subscription session vs the request session!
	return serviceUnsupported(req.RequestHeader), nil
}

// https://reference.opcfoundation.org/Core/Part4/v105/docs/5.13.8
func (s *SubscriptionService) DeleteSubscriptions(sc *uasc.SecureChannel, r ua.Request, reqID uint32) (ua.Response, error) {
	if s.srv.cfg.logger != nil {
		s.srv.cfg.logger.Debug("Handling %T", r)
	}

	req, err := safeReq[*ua.DeleteSubscriptionsRequest](r)
	if err != nil {
		return nil, err
	}
	session := s.srv.Session(req.Header())
	if session == nil {
		// A token that names no session owns nothing: Bad_SessionIdInvalid.
		return nil, ua.StatusBadSessionIDInvalid
	}

	s.Mu.Lock()
	defer s.Mu.Unlock()

	results := make([]ua.StatusCode, len(req.SubscriptionIDs))
	for i := range req.SubscriptionIDs {

		subid := req.SubscriptionIDs[i]
		if s.srv.cfg.logger != nil {
			s.srv.cfg.logger.Info("Subscription %d deleted by client", subid)
		}
		sub, ok := s.Subs[subid]
		if !ok {
			results[i] = ua.StatusBadSubscriptionIDInvalid
			continue
		}
		if session.AuthTokenID.String() != sub.Session.AuthTokenID.String() {
			results[i] = ua.StatusBadSessionIDInvalid
			continue
		}
		// delete subscription gets the lock so we set them up to run in the background
		// once this function releases its lock
		go s.DeleteSubscription(subid)
		results[i] = ua.StatusOK
	}
	return &ua.DeleteSubscriptionsResponse{
		ResponseHeader: &ua.ResponseHeader{
			Timestamp:          time.Now(),
			RequestHandle:      req.RequestHeader.RequestHandle,
			ServiceResult:      ua.StatusOK,
			ServiceDiagnostics: &ua.DiagnosticInfo{},
			StringTable:        []string{},
			AdditionalHeader:   ua.NewExtensionObject(nil),
		},
		Results:         results,                //                  []StatusCode
		DiagnosticInfos: []*ua.DiagnosticInfo{}, //          []*DiagnosticInfo
	}, nil
}

type PubReq struct {
	// The data of the publish request
	Req *ua.PublishRequest

	// The request ID (from the header) of the publish request.  This has to be used when replying.
	ID uint32

	// The secure channel the publish request arrived on. The response has to
	// go back on this channel: a client that lost its connection re-activates
	// the session on a new secure channel and keeps publishing from there, while
	// the subscription was created on the old, now dead, channel.
	Channel *uasc.SecureChannel
}

// channelFor returns the secure channel a publish response has to be sent on.
func (s *Subscription) channelFor(pubreq PubReq) *uasc.SecureChannel {
	if pubreq.Channel != nil {
		return pubreq.Channel
	}
	return s.Channel
}

// This is the type that with its run() function will work in the bakground fullfilling subscription
// publishes.
//
// MonitoredItems will send updates on the NotifyChannel to let the background task know that
// an event has occured that needs to be published.
type Subscription struct {
	srv                       *SubscriptionService
	Session                   *session
	ID                        uint32
	RevisedPublishingInterval float64
	RevisedLifetimeCount      uint32
	RevisedMaxKeepAliveCount  uint32
	// MaxNotificationsPerPublish is the largest number of notifications in
	// one publish response, as revisedMaxNotifications revised it.
	MaxNotificationsPerPublish uint32
	Channel                    *uasc.SecureChannel
	SequenceID                 uint32
	//SeqNums                   map[uint32]struct{}
	T *time.Ticker

	NotifyChannel chan *ua.MonitoredItemNotification
	ModifyChannel chan *ua.ModifySubscriptionRequest

	// the running flag and shutdown channel are used to signal the background task that it should stop.
	// multiple places can kill the subscription so make sure you check the running flag using the mutex
	// before closing the shutdown channel.
	Mu       sync.Mutex
	running  bool
	shutdown chan struct{}
}

func NewSubscription() *Subscription {
	return &Subscription{
		//SeqNums:       map[uint32]struct{}{},
		NotifyChannel: make(chan *ua.MonitoredItemNotification, 100),
		ModifyChannel: make(chan *ua.ModifySubscriptionRequest, 2),
		shutdown:      make(chan struct{}),
	}
}

func (s *Subscription) Update(req *ua.ModifySubscriptionRequest) {
	s.RevisedPublishingInterval = revisePublishingInterval(req.RequestedPublishingInterval)
	s.RevisedLifetimeCount = req.RequestedLifetimeCount
	s.RevisedMaxKeepAliveCount = req.RequestedMaxKeepAliveCount
	s.MaxNotificationsPerPublish = revisedMaxNotifications(req.MaxNotificationsPerPublish)
}

// DefaultMaxNotificationsPerPublish is the largest number of notifications
// the server puts in one publish response. It applies when the client sets
// no limit, which it does with zero, or a larger one. It bounds the work of
// encoding one response; the client's message limits can lower the number
// further for a single response.
const DefaultMaxNotificationsPerPublish = 10000

// revisedMaxNotifications returns the number of notifications per publish
// response the server uses for a client's maxNotificationsPerPublish, where
// zero means the client sets no limit (Part 4 §5.14.2.2).
func revisedMaxNotifications(requested uint32) uint32 {
	if requested == 0 || requested > DefaultMaxNotificationsPerPublish {
		return DefaultMaxNotificationsPerPublish
	}
	return requested
}

// notificationQueue holds the notifications waiting to be published, at most
// one per monitored item: a newer value replaces the queued one in place.
// Items leave in the order they were first queued, so that an item is not
// delayed behind later ones when the queue is sent over several publish
// responses.
type notificationQueue struct {
	items []*ua.MonitoredItemNotification
	index map[uint32]int // ClientHandle -> position in items
}

func newNotificationQueue() *notificationQueue {
	return &notificationQueue{index: make(map[uint32]int)}
}

func (q *notificationQueue) Len() int { return len(q.items) }

// Add queues n, or replaces the queued notification of the same item.
func (q *notificationQueue) Add(n *ua.MonitoredItemNotification) {
	if i, ok := q.index[n.ClientHandle]; ok {
		q.items[i] = n
		return
	}
	q.index[n.ClientHandle] = len(q.items)
	q.items = append(q.items, n)
}

// Peek returns the first n queued notifications without removing them.
func (q *notificationQueue) Peek(n int) []*ua.MonitoredItemNotification {
	if n > len(q.items) {
		n = len(q.items)
	}
	return q.items[:n]
}

// Drop removes the first n queued notifications.
func (q *notificationQueue) Drop(n int) {
	if n > len(q.items) {
		n = len(q.items)
	}
	for _, it := range q.items[:n] {
		delete(q.index, it.ClientHandle)
	}
	rest := make([]*ua.MonitoredItemNotification, len(q.items)-n)
	copy(rest, q.items[n:])
	q.items = rest
	for i, it := range q.items {
		q.index[it.ClientHandle] = i
	}
}

func (s *Subscription) Start() {
	go s.run()

}

func (s *Subscription) keepalive(pubreq PubReq) error {
	eo := make([]*ua.ExtensionObject, 0)

	msg := ua.NotificationMessage{
		SequenceNumber:   s.SequenceID + 1, // not sure why but ua expert wants the next sequence number on keepalives.
		PublishTime:      time.Now(),
		NotificationData: eo,
	}

	response := &ua.PublishResponse{
		ResponseHeader: &ua.ResponseHeader{
			Timestamp:          time.Now(),
			RequestHandle:      pubreq.Req.RequestHeader.RequestHandle,
			ServiceResult:      ua.StatusOK,
			ServiceDiagnostics: &ua.DiagnosticInfo{},
			StringTable:        []string{},
			AdditionalHeader:   ua.NewExtensionObject(nil),
		},
		SubscriptionID:           s.ID,
		MoreNotifications:        false,
		NotificationMessage:      &msg,
		AvailableSequenceNumbers: []uint32{}, // an empty array indicates taht we don't support retransmission of messages
		Results:                  []ua.StatusCode{},
		DiagnosticInfos:          []*ua.DiagnosticInfo{},
	}
	return s.channelFor(pubreq).SendResponseWithContext(context.Background(), pubreq.ID, response)
}

// this function should be run as a go-routine and will handle sending data out
// to the client at the correct rate assuming there are publish requests queued up.
// if the function returns it deletes the subscription
func (s *Subscription) run() {
	// if this go routine dies, we need to delete ourselves.
	defer func() {
		if s.srv.srv.cfg.logger != nil {
			s.srv.srv.cfg.logger.Info("Subscription %d shutting down.", s.ID)
		}
		s.srv.deleteSubscription(s.ID, s)
	}()

	keepalive_counter := 0
	lifetime_counter := 0
	//TODO: if a sub is modified, this ticker time may need to change.
	s.T = time.NewTicker(time.Millisecond * time.Duration(s.RevisedPublishingInterval))
	defer s.T.Stop()

	// This is the master run event loop.  It has effectively 3 states that it can be in.  The first two are designated with
	// the labels L0, and L2.  Everything after the L2 loop is the third state where we send any pending notifications.
	// The states always go L0 -> L2 -> Sending -> L0.  L0 and L2 are both places where we wait so they are done as for loops with
	// breaks to go to the next state.
	// The sending state always runs to completion.
	//
	// L0 waits for our notification interval to expire.  Any notifications that come in
	// while waiting will be stored in the publishQueue.  Once the interval expires, we'll move on to L2 if we've got notifications.
	// In L2 we wait for a publish request.  If we get one, we'll publish the notifications in the publishQueue.  If we don't
	// get a publish request, we'll continue to count intervals without a publish request.
	//
	// In L0 and L2, If we get to the lifetime count without a publish request, we'll kill the subscription.
	//
	// One publish response carries at most MaxNotificationsPerPublish notifications, and fewer when that many
	// would exceed the client's message limits. The notifications that do not fit stay queued, the response
	// sets MoreNotifications, and the loop skips L0: the next publish request is answered without waiting for
	// the publishing interval (Part 4 §5.14.1.2).

	// notifications collected for the next publish responses. A notification
	// only leaves the queue after a response that carries it was sent: if
	// the send fails it is kept for the next publish request.
	publishQueue := newNotificationQueue()
	// moreNotifications is true when the last response left notifications queued.
	moreNotifications := false
	for {

		// Collect notifications until our publication interval is ready
	L0:
		for !moreNotifications {
			select {
			case <-s.shutdown:
				return
			case newNotification := <-s.NotifyChannel:
				publishQueue.Add(newNotification)
			case <-s.T.C:
				if publishQueue.Len() == 0 {
					// nothing to publish, increment the keepalive counter and send a keepalive if it
					// has been enough intervals.
					keepalive_counter++
					if keepalive_counter > int(s.RevisedMaxKeepAliveCount) {
						keepalive_counter = 0
						select {
						case pubreq := <-s.Session.PublishRequests:
							// A send error only means this publish request cannot be answered
							// (its channel is gone). The subscription belongs to the session,
							// not to the channel: it only expires via the lifetime counter.
							if err := s.keepalive(pubreq); err != nil {
								if s.srv.srv.cfg.logger != nil {
									s.srv.srv.cfg.logger.Warn("problem sending keepalive to subscription #%d: %v", s.ID, err)
								}
							}
						default:
							lifetime_counter++
							if lifetime_counter > int(s.RevisedLifetimeCount) {
								if s.srv.srv.cfg.logger != nil {
									s.srv.srv.cfg.logger.Warn("Subscription #%d timed out.", s.ID)
								}
								return
							}
						}
					}
					continue // nothing to publish this interval
				}
				// we have things to publish so we'll break out to do that.
				break L0
			case update := <-s.ModifyChannel:
				s.Update(update)
			}
		}
		var pubreq PubReq

		// now we need to continue to collect notifications until we've got a publish request
	L2:
		for {
			select {
			case <-s.shutdown:
				return
			case pubreq = <-s.Session.PublishRequests:
				// once we get a publish request, we should move on to publish them back
				break L2
			case newNotification := <-s.NotifyChannel:
				publishQueue.Add(newNotification)

			case <-s.T.C:
				// we had another tick without a publish request.
				lifetime_counter++
				if lifetime_counter > int(s.RevisedLifetimeCount) {
					if s.srv.srv.cfg.logger != nil {
						s.srv.srv.cfg.logger.Warn("Subscription %d timed out.", s.ID)
					}
					return
				}
			}
		}
		lifetime_counter = 0
		keepalive_counter = 0

		s.SequenceID++
		if s.SequenceID == 0 {
			// per the spec, the sequence ID cannot be 0
			s.SequenceID = 1
		}
		if s.srv.srv.cfg.logger != nil {
			s.srv.srv.cfg.logger.Debug("Got publish req on sub #%d.  Sequence %d", s.ID, s.SequenceID)
		}
		// then get the tags and send them back to the client

		//for x := range pubreq.Req.SubscriptionAcknowledgements {
		//a := pubreq.Req.SubscriptionAcknowledgements[x]
		//delete(s.SeqNums, a.SequenceNumber)
		//}

		// Send as many queued notifications as fit. A response that exceeds the client's message limits is
		// refused before anything is written, so the batch is halved and sent again with the same publish
		// request and sequence number.
		n := int(revisedMaxNotifications(s.MaxNotificationsPerPublish))
		for {
			batch := publishQueue.Peek(n)
			more := publishQueue.Len() > len(batch)
			err := s.channelFor(pubreq).SendResponseWithContext(context.Background(), pubreq.ID, s.dataChangeResponse(pubreq, batch, more))
			if errors.Is(err, ua.StatusBadResponseTooLarge) && len(batch) > 1 {
				n = len(batch) / 2
				continue
			}
			if errors.Is(err, ua.StatusBadResponseTooLarge) {
				// One notification alone exceeds the client's limits. It can never be delivered, so it is
				// dropped and this request is answered with the notifications that follow it, or with a
				// keep-alive when there are none.
				if s.srv.srv.cfg.logger != nil {
					s.srv.srv.cfg.logger.Warn("subscription #%d: the notification for client handle %d exceeds the client's message limits; dropped",
						s.ID, batch[0].ClientHandle)
				}
				publishQueue.Drop(1)
				if publishQueue.Len() > 0 {
					n = int(revisedMaxNotifications(s.MaxNotificationsPerPublish))
					continue
				}
				// No notification message was sent, so its sequence number is not used.
				s.rollbackSequenceID()
				moreNotifications = false
				if err := s.keepalive(pubreq); err != nil {
					if s.srv.srv.cfg.logger != nil {
						s.srv.srv.cfg.logger.Warn("problem sending keepalive to subscription #%d: %v", s.ID, err)
					}
				}
				break
			}
			if err != nil {
				// The channel of this publish request is gone (the client reconnected
				// or went away). Keep the notifications and their sequence number for
				// the next publish request, so the client sees no gap; the
				// subscription only expires via the lifetime counter.
				s.rollbackSequenceID()
				if s.srv.srv.cfg.logger != nil {
					s.srv.srv.cfg.logger.Warn("problem sending publish response for subscription #%d: %v", s.ID, err)
				}
				break
			}
			if s.srv.srv.cfg.logger != nil {
				s.srv.srv.cfg.logger.Debug("Published %d items OK for %d, %d still queued", len(batch), s.ID, publishQueue.Len()-len(batch))
			}
			publishQueue.Drop(len(batch))
			moreNotifications = more
			break
		}
		// wait till we've got a publish request.
	}
}

// rollbackSequenceID takes back the sequence number of a notification
// message that was not sent, so that the next one uses it.
func (s *Subscription) rollbackSequenceID() {
	s.SequenceID--
	if s.SequenceID == 0 {
		s.SequenceID = ^uint32(0)
	}
}

// dataChangeResponse returns the publish response to pubreq that carries
// items under the subscription's current sequence number.
func (s *Subscription) dataChangeResponse(pubreq PubReq, items []*ua.MonitoredItemNotification, more bool) *ua.PublishResponse {
	dcn := ua.DataChangeNotification{
		MonitoredItems:  items,
		DiagnosticInfos: []*ua.DiagnosticInfo{},
	}
	eo := make([]*ua.ExtensionObject, 1)
	eo[0] = ua.NewExtensionObject(&dcn)
	eo[0].UpdateMask()

	//s.SeqNums[s.SequenceID] = struct{}{}

	return &ua.PublishResponse{
		ResponseHeader: &ua.ResponseHeader{
			Timestamp:          time.Now(),
			RequestHandle:      pubreq.Req.RequestHeader.RequestHandle,
			ServiceResult:      ua.StatusOK,
			ServiceDiagnostics: &ua.DiagnosticInfo{},
			StringTable:        []string{},
			AdditionalHeader:   ua.NewExtensionObject(nil),
		},
		SubscriptionID:    s.ID,
		MoreNotifications: more,
		NotificationMessage: &ua.NotificationMessage{
			SequenceNumber:   s.SequenceID,
			PublishTime:      time.Now(),
			NotificationData: eo,
		},
		AvailableSequenceNumbers: []uint32{}, // an empty array indicates taht we don't support retransmission of messages
		Results:                  []ua.StatusCode{},
		DiagnosticInfos:          []*ua.DiagnosticInfo{},
	}
}

//PublishRequest_Encoding_DefaultBinary
