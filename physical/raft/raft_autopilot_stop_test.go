// Copyright IBM Corp. 2016, 2026
// SPDX-License-Identifier: BUSL-1.1

package raft

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/raft"
	autopilot "github.com/hashicorp/raft-autopilot"
)

type testConfigurationFuture struct{}

func (testConfigurationFuture) Error() error                      { return nil }
func (testConfigurationFuture) Index() uint64                     { return 0 }
func (testConfigurationFuture) Configuration() raft.Configuration { return raft.Configuration{} }

// blockingAutopilotDelegate returns from the first configuration request,
// which Start makes synchronously, and blocks in the next one, which the
// periodic state updater makes.
type blockingAutopilotDelegate struct {
	calls   atomic.Int32
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (d *blockingAutopilotDelegate) AutopilotConfig() *autopilot.Config {
	if d.calls.Add(1) == 1 {
		return &autopilot.Config{}
	}
	d.once.Do(func() { close(d.started) })
	<-d.release
	return &autopilot.Config{}
}

func (d *blockingAutopilotDelegate) NotifyState(*autopilot.State) {}

func (d *blockingAutopilotDelegate) FetchServerStats(context.Context, map[raft.ServerID]*autopilot.Server) map[raft.ServerID]*autopilot.ServerStats {
	return nil
}

func (d *blockingAutopilotDelegate) KnownServers() map[raft.ServerID]*autopilot.Server {
	return nil
}

func (d *blockingAutopilotDelegate) RemoveFailedServer(*autopilot.Server) {}

func TestRaftBackend_StopAutopilotReleasesLockWhileWaiting(t *testing.T) {
	mockRaft := &autopilot.MockRaft{}
	mockRaft.On("State").Return(raft.Leader)
	mockRaft.On("Leader").Return(raft.ServerAddress(""))
	mockRaft.On("LastIndex").Return(uint64(0))
	mockRaft.On("Stats").Return(map[string]string{"last_log_term": "1"})
	mockRaft.On("GetConfiguration").Return(testConfigurationFuture{})

	delegate := &blockingAutopilotDelegate{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	var releaseOnce sync.Once
	release := func() {
		releaseOnce.Do(func() { close(delegate.release) })
	}
	defer release()

	ap := autopilot.New(
		mockRaft,
		delegate,
		autopilot.WithUpdateInterval(10*time.Millisecond),
		autopilot.WithReconcileInterval(time.Hour),
	)
	ap.DisableReconciliation()

	b := &RaftBackend{
		autopilot:               ap,
		followerHeartbeatTicker: time.NewTicker(time.Hour),
	}
	ap.Start(context.Background())

	select {
	case <-delegate.started:
	case <-time.After(5 * time.Second):
		t.Fatal("autopilot did not start a second state update")
	}

	stopDone := make(chan struct{})
	go func() {
		b.StopAutopilot()
		close(stopDone)
	}()

	// Give StopAutopilot time to reach the wait. The old implementation held
	// b.l here while waiting for the blocked worker; with the fix the lock is
	// released before waiting.
	time.Sleep(100 * time.Millisecond)

	lockObservedFree := false
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if b.l.TryLock() {
			b.l.Unlock()
			lockObservedFree = true
			break
		}
		time.Sleep(time.Millisecond)
	}
	if !lockObservedFree {
		t.Error("StopAutopilot holds the backend lock while waiting for a running autopilot")
	}
	select {
	case <-stopDone:
		t.Error("StopAutopilot returned before the blocked autopilot worker finished")
	default:
	}

	release()
	select {
	case <-stopDone:
	case <-time.After(5 * time.Second):
		t.Fatal("StopAutopilot did not return after the autopilot round finished")
	}

	b.l.RLock()
	defer b.l.RUnlock()
	if b.autopilot != nil {
		t.Error("StopAutopilot did not clear the autopilot instance")
	}
}
