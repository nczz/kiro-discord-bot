package channel

import (
	"strings"
	"time"
)

// ConversationLeaseTTL bounds how long an explicitly activated conversation
// can accept unmentioned follow-ups. Leases are runtime-only and never confer
// Discord permissions or actor authority.
const ConversationLeaseTTL = 10 * time.Minute

const (
	ConversationLeaseReasonParticipant = "participant_lease"
	ConversationLeaseReasonRoom        = "room_lease"
	ConversationLeaseReasonReply       = "reply_to_agent"
)

type conversationLease struct {
	roomUntil       time.Time
	participants    map[string]time.Time
	responseMessage map[string]time.Time
}

// ConversationLeaseStatus is a content-free diagnostic snapshot.
type ConversationLeaseStatus struct {
	RoomActive   bool
	Participants int
	ReplyAnchors int
	Remaining    time.Duration
}

// ActivateConversation grants the actor a participant lease and optionally
// opens a room lease for the target. A zero time uses the current time.
func (m *Manager) ActivateConversation(targetID, userID string, room bool, now time.Time) {
	if m == nil || strings.TrimSpace(targetID) == "" {
		return
	}
	now = conversationLeaseNow(now)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopping {
		return
	}
	lease := m.ensureConversationLeaseLocked(targetID)
	if userID = strings.TrimSpace(userID); userID != "" {
		lease.participants[userID] = now.Add(ConversationLeaseTTL)
	}
	if room {
		lease.roomUntil = now.Add(ConversationLeaseTTL)
	}
}

// OpenConversationRoom activates target-scoped follow-ups without granting a
// participant identity. The first admitted human is still attributed normally.
func (m *Manager) OpenConversationRoom(targetID string, now time.Time) {
	m.ActivateConversation(targetID, "", true, now)
}

// AdmitConversationFollowup admits a message through a tracked agent reply,
// an active participant lease, or an active room lease. Successful admission
// refreshes the relevant sliding lease and adds the actor as a participant.
func (m *Manager) AdmitConversationFollowup(targetID, userID, replyMessageID string, now time.Time) (bool, string) {
	if m == nil || strings.TrimSpace(targetID) == "" || strings.TrimSpace(userID) == "" {
		return false, ""
	}
	now = conversationLeaseNow(now)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopping {
		return false, ""
	}
	lease := m.activeConversationLeaseLocked(targetID, now)
	if lease == nil {
		return false, ""
	}

	reason := ""
	if replyMessageID = strings.TrimSpace(replyMessageID); replyMessageID != "" && lease.responseMessage[replyMessageID].After(now) {
		reason = ConversationLeaseReasonReply
	} else if lease.participants[userID].After(now) {
		reason = ConversationLeaseReasonParticipant
	} else if lease.roomUntil.After(now) {
		reason = ConversationLeaseReasonRoom
	}
	if reason == "" {
		return false, ""
	}

	expiresAt := now.Add(ConversationLeaseTTL)
	lease.participants[userID] = expiresAt
	if lease.roomUntil.After(now) {
		lease.roomUntil = expiresAt
	}
	return true, reason
}

// RecordConversationResponse records an actual Discord message produced by an
// agent final response. Replies to the message may join the conversation even
// when Discord reply pings are disabled.
func (m *Manager) RecordConversationResponse(targetID, messageID string, now time.Time) {
	if m == nil || strings.TrimSpace(targetID) == "" || strings.TrimSpace(messageID) == "" {
		return
	}
	now = conversationLeaseNow(now)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopping {
		return
	}
	lease := m.ensureConversationLeaseLocked(targetID)
	lease.responseMessage[messageID] = now.Add(ConversationLeaseTTL)
	if lease.roomUntil.After(now) {
		lease.roomUntil = now.Add(ConversationLeaseTTL)
	}
}

func (m *Manager) ClearConversationLease(targetID string) {
	if m == nil || strings.TrimSpace(targetID) == "" {
		return
	}
	m.mu.Lock()
	delete(m.conversationLeases, targetID)
	m.mu.Unlock()
}

func (m *Manager) ConversationLeaseStatus(targetID string, now time.Time) ConversationLeaseStatus {
	if m == nil || strings.TrimSpace(targetID) == "" {
		return ConversationLeaseStatus{}
	}
	now = conversationLeaseNow(now)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopping {
		return ConversationLeaseStatus{}
	}
	lease := m.activeConversationLeaseLocked(targetID, now)
	if lease == nil {
		return ConversationLeaseStatus{}
	}
	status := ConversationLeaseStatus{
		RoomActive:   lease.roomUntil.After(now),
		Participants: len(lease.participants),
		ReplyAnchors: len(lease.responseMessage),
	}
	latest := lease.roomUntil
	for _, expiresAt := range lease.participants {
		if expiresAt.After(latest) {
			latest = expiresAt
		}
	}
	for _, expiresAt := range lease.responseMessage {
		if expiresAt.After(latest) {
			latest = expiresAt
		}
	}
	if latest.After(now) {
		status.Remaining = latest.Sub(now)
	}
	return status
}

func conversationLeaseNow(now time.Time) time.Time {
	if now.IsZero() {
		return time.Now()
	}
	return now
}

func (m *Manager) ensureConversationLeaseLocked(targetID string) *conversationLease {
	if m.conversationLeases == nil {
		m.conversationLeases = make(map[string]*conversationLease)
	}
	lease := m.conversationLeases[targetID]
	if lease == nil {
		lease = &conversationLease{
			participants:    make(map[string]time.Time),
			responseMessage: make(map[string]time.Time),
		}
		m.conversationLeases[targetID] = lease
	}
	return lease
}

func (m *Manager) activeConversationLeaseLocked(targetID string, now time.Time) *conversationLease {
	lease := m.conversationLeases[targetID]
	if lease == nil {
		return nil
	}
	if !lease.roomUntil.After(now) {
		lease.roomUntil = time.Time{}
	}
	for userID, expiresAt := range lease.participants {
		if !expiresAt.After(now) {
			delete(lease.participants, userID)
		}
	}
	for messageID, expiresAt := range lease.responseMessage {
		if !expiresAt.After(now) {
			delete(lease.responseMessage, messageID)
		}
	}
	if lease.roomUntil.IsZero() && len(lease.participants) == 0 && len(lease.responseMessage) == 0 {
		delete(m.conversationLeases, targetID)
		return nil
	}
	return lease
}
