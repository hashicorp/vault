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

	ticker := time.NewTicker(time.Hour)
	stopCh := make(chan struct{})
	doneCh := make(chan struct{})
	b := &RaftBackend{
		autopilot:               ap,
		followerHeartbeatTicker: ticker,
		followerHeartbeatStopCh: stopCh,
		followerHeartbeatDoneCh: doneCh,
	}
	ap.Start(context.Background())
	go b.startFollowerHeartbeatTracker(ticker.C, stopCh, doneCh)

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

	// The fix clears b.autopilot and releases b.l before waiting for the
	// worker. Poll for b.autopilot == nil under a successful TryRLock: the old
	// implementation holds b.l while waiting and clears the field only after
	// the worker finishes, so this cannot pass on the old code.
	observedCleared := false
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if b.l.TryRLock() {
			cleared := b.autopilot == nil
			b.l.RUnlock()
			if cleared {
				observedCleared = true
				break
			}
		}
		time.Sleep(time.Millisecond)
	}
	if !observedCleared {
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
	select {
	case <-doneCh:
	case <-time.After(2 * time.Second):
		t.Error("StopAutopilot did not stop the follower heartbeat tracker")
	}

	b.l.RLock()
	defer b.l.RUnlock()
	if b.autopilot != nil {
		t.Error("StopAutopilot did not clear the autopilot instance")
	}
	if b.followerHeartbeatTicker != nil || b.followerHeartbeatStopCh != nil || b.followerHeartbeatDoneCh != nil {
		t.Error("StopAutopilot did not clear the follower heartbeat tracker state")
	}
}

func TestDelegate_LeaderServerDoesNotDeadlockWithPendingWriter(t *testing.T) {
	b := &RaftBackend{}
	d := NewDelegate(b, nil, nil)
	d.localID = "local"
	d.effectiveSDKVersion = "1.0.0"
	d.upgradeVersion = "1.1.0"
	d.redundancyZone = "zone-a"

	// KnownServers calls leaderServer while holding the backend read lock.
	// Queue a writer, then run leaderServer: the old implementation called
	// UpgradeVersion/RedundancyZone, which take the read lock again and block
	// behind the pending writer.
	b.l.RLock()
	writerAcquired := make(chan struct{})
	go func() {
		b.l.Lock()
		close(writerAcquired)
		b.l.Unlock()
	}()
	time.Sleep(50 * time.Millisecond)

	leaderDone := make(chan struct{})
	var server *autopilot.Server
	go func() {
		server = d.leaderServer()
		close(leaderDone)
	}()
	select {
	case <-leaderDone:
		b.l.RUnlock()
	case <-time.After(2 * time.Second):
		b.l.RUnlock()
		t.Fatal("leaderServer deadlocked with a pending backend lock writer")
	}
	select {
	case <-writerAcquired:
	case <-time.After(2 * time.Second):
		t.Fatal("pending backend lock writer did not acquire the lock after leaderServer returned")
	}
	if server == nil || server.ID != "local" || server.Version != "1.0.0" {
		t.Fatalf("leaderServer() = %#v, want leader local at version 1.0.0", server)
	}
}
