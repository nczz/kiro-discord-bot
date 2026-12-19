package channel

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

const threadListenPolicyVersion = 2

type ThreadListenSource string

const (
	ThreadListenSourceLegacyUnknown ThreadListenSource = "legacy_unknown"
	ThreadListenSourceGatewayEvent  ThreadListenSource = "gateway_event"
	ThreadListenSourceBotJob        ThreadListenSource = "bot_job"
	ThreadListenSourceExplicit      ThreadListenSource = "explicit"
)

// ThreadListenMetadata adds provenance without changing the legacy-compatible
// mode stored in thread_modes.json.
type ThreadListenMetadata struct {
	Mode          string             `json:"mode"`
	ParentID      string             `json:"parentId,omitempty"`
	Source        ThreadListenSource `json:"source"`
	Reason        string             `json:"reason,omitempty"`
	PolicyVersion int                `json:"policyVersion"`
}

func newThreadListenMetadata(mode, parentID string, source ThreadListenSource, reason string) ThreadListenMetadata {
	if strings.TrimSpace(reason) == "" {
		reason = "open"
	}
	return ThreadListenMetadata{
		Mode:          mode,
		ParentID:      strings.TrimSpace(parentID),
		Source:        source,
		Reason:        strings.TrimSpace(reason),
		PolicyVersion: threadListenPolicyVersion,
	}
}

func (m ThreadListenMetadata) validFor(mode string) bool {
	return (mode == "full" || mode == "mention") &&
		m.Mode == mode &&
		m.PolicyVersion == threadListenPolicyVersion &&
		threadListenSourcePriority(m.Source) > 0
}

func threadListenSourcePriority(source ThreadListenSource) int {
	switch source {
	case ThreadListenSourceGatewayEvent:
		return 1
	case ThreadListenSourceBotJob:
		return 2
	case ThreadListenSourceExplicit:
		return 3
	default:
		return 0
	}
}

func (m *Manager) threadListenMetadataPath() string {
	if m.dataDir == "" {
		return ""
	}
	return filepath.Join(m.dataDir, "thread_listen_meta.json")
}

func (m *Manager) loadThreadListenMetadata() error {
	path := m.threadListenMetadataPath()
	if path == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var persisted map[string]ThreadListenMetadata
	if err := json.Unmarshal(data, &persisted); err != nil {
		return err
	}
	for threadID, metadata := range persisted {
		mode, ok := m.threadListen[threadID]
		if ok && metadata.validFor(mode) {
			m.threadListenMeta[threadID] = metadata
		}
	}
	return nil
}

func (m *Manager) saveThreadListenMetadataLocked() error {
	path := m.threadListenMetadataPath()
	if path == "" {
		return nil
	}
	persisted := make(map[string]ThreadListenMetadata, len(m.threadListenMeta))
	for threadID, metadata := range m.threadListenMeta {
		if mode, ok := m.threadListen[threadID]; ok && metadata.validFor(mode) {
			persisted[threadID] = metadata
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(persisted, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ThreadListenMetadataFor returns persisted provenance. Legacy snapshots are
// represented explicitly without mutating their existing mode.
func (m *Manager) ThreadListenMetadataFor(threadID string) (ThreadListenMetadata, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	mode, ok := m.threadListen[threadID]
	if !ok {
		return ThreadListenMetadata{}, false
	}
	if metadata, ok := m.threadListenMeta[threadID]; ok && metadata.validFor(mode) {
		return metadata, true
	}
	return ThreadListenMetadata{
		Mode:          mode,
		Source:        ThreadListenSourceLegacyUnknown,
		Reason:        "legacy_unknown",
		PolicyVersion: 1,
	}, true
}
