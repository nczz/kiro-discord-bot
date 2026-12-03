package channel

import (
	"testing"

	"github.com/nczz/kiro-discord-bot/acp"
)

func TestManagerRuntimeStatsCountsAgentsBusyWorkersAndQueue(t *testing.T) {
	channelWorker := newWorker("channel", nil, 2, 0, 0, 0, nil, "")
	channelWorker.queue <- &Job{}
	channelWorker.currentJobActive = true
	threadWorker := newWorker("thread", nil, 2, 0, 0, 0, nil, "")
	threadWorker.queue <- &Job{}

	manager := &Manager{
		agents:  map[string]*acp.Agent{"channel": {}},
		workers: map[string]*Worker{"channel": channelWorker},
		threadAgents: map[string]*threadAgentEntry{
			"thread": {threadID: "thread", worker: threadWorker},
		},
	}
	got := manager.RuntimeStats()
	if got.ActiveChannelAgents != 1 || got.ActiveThreadAgents != 1 || got.BusyWorkers != 1 || got.QueuedJobs != 2 {
		t.Fatalf("RuntimeStats = %+v", got)
	}
}
