package server

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gopcua/opcua/id"
	"github.com/gopcua/opcua/ua"
	"github.com/stretchr/testify/require"
)

// browseHookLogger calls hook once, from inside the first Browse of a
// NodeNameSpace, at the point where Browse logs the request.
type browseHookLogger struct {
	once sync.Once
	hook func()
}

func (l *browseHookLogger) Debug(msg string, args ...any) {
	if strings.HasPrefix(msg, "BrowseRequest") {
		l.once.Do(l.hook)
	}
}
func (l *browseHookLogger) Error(msg string, args ...any) {}
func (l *browseHookLogger) Info(msg string, args ...any)  {}
func (l *browseHookLogger) Warn(msg string, args ...any)  {}

// TestBrowseReturnsWhileAddNodeWaits starts an AddNode on the browsed
// namespace from inside a Browse and expects both to finish.
//
// A sync.RWMutex blocks new readers once a writer waits. If Browse holds the
// namespace lock for reading and takes it again for a lookup, an AddNode that
// arrives between the two acquisitions waits for the first, the second waits
// for the AddNode, and neither returns.
func TestBrowseReturnsWhileAddNodeWaits(t *testing.T) {
	// writerHeadStart is how long Browse stays at its log line after the
	// AddNode goroutine is about to take the lock. A fixed Browse passes
	// whatever the value. An unfixed one fails whenever the goroutine reaches
	// the lock inside the window.
	const writerHeadStart = 100 * time.Millisecond
	const deadline = 5 * time.Second

	run := func(t *testing.T, setup func(s *Server) (browsed NameSpace, bd *ua.BrowseDescription, added *Node)) {
		logger := &browseHookLogger{}
		s := New(SetLogger(logger))
		ns, bd, added := setup(s)

		addDone := make(chan struct{})
		logger.hook = func() {
			started := make(chan struct{})
			go func() {
				close(started)
				ns.AddNode(added)
				close(addDone)
			}()
			<-started
			time.Sleep(writerHeadStart)
		}

		browseDone := make(chan *ua.BrowseResult, 1)
		go func() { browseDone <- ns.Browse(bd) }()

		select {
		case res := <-browseDone:
			require.Equal(t, ua.StatusGood, res.StatusCode)
			require.NotEmpty(t, res.References)
		case <-time.After(deadline):
			t.Fatalf("Browse did not return within %s of an AddNode on the same namespace", deadline)
		}
		select {
		case <-addDone:
		case <-time.After(deadline):
			t.Fatalf("AddNode did not return within %s of the Browse returning", deadline)
		}
	}

	t.Run("lookup of the browsed node and its targets", func(t *testing.T) {
		run(t, func(s *Server) (NameSpace, *ua.BrowseDescription, *Node) {
			ns := NewNodeNameSpace(s, "test")
			parent := ns.Objects()
			parent.AddRef(ns.AddNewVariableNode("child", int32(1)), id.HasComponent, true)
			added := NewVariableNode(ua.NewStringNodeID(ns.ID(), "added"), "added", int32(2))
			return ns, browseDesc(parent.ID()), added
		})
	})

	// The subtypes of the requested reference type are read from namespace 0,
	// so a Browse of a namespace 0 node looks them up in the namespace it is
	// browsing.
	t.Run("lookup of reference subtypes in namespace 0", func(t *testing.T) {
		run(t, func(s *Server) (NameSpace, *ua.BrowseDescription, *Node) {
			ns0, err := s.Namespace(0)
			require.NoError(t, err)
			bd := browseDesc(ua.NewNumericNodeID(0, id.ObjectsFolder))
			bd.ReferenceTypeID = ua.NewNumericNodeID(0, id.HierarchicalReferences)
			added := NewVariableNode(ua.NewStringNodeID(0, "added"), "added", int32(2))
			return ns0, bd, added
		})
	})
}
