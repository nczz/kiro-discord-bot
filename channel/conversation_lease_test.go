package channel

import (
	"testing"
	"time"
)

func TestConversationParticipantLeaseIsSlidingAndExpires(t *testing.T) {
	m := NewManager(ManagerConfig{})
	now := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	m.ActivateConversation("channel", "user-a", false, now)

	allowed, reason := m.AdmitConversationFollowup("channel", "user-a", "", now.Add(ConversationLeaseTTL-time.Second))
	if !allowed || reason != ConversationLeaseReasonParticipant {
		t.Fatalf("active participant = (%v, %q)", allowed, reason)
	}
	if allowed, _ := m.AdmitConversationFollowup("channel", "user-a", "", now.Add(2*ConversationLeaseTTL)); allowed {
		t.Fatal("participant lease remained active after refreshed expiry")
	}
}

func TestConversationRoomLetsNewParticipantJoin(t *testing.T) {
	m := NewManager(ManagerConfig{})
	now := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	m.OpenConversationRoom("thread", now)

	allowed, reason := m.AdmitConversationFollowup("thread", "user-b", "", now.Add(time.Minute))
	if !allowed || reason != ConversationLeaseReasonRoom {
		t.Fatalf("room admission = (%v, %q)", allowed, reason)
	}
	allowed, reason = m.AdmitConversationFollowup("thread", "user-b", "", now.Add(2*time.Minute))
	if !allowed || reason != ConversationLeaseReasonParticipant {
		t.Fatalf("joined participant = (%v, %q)", allowed, reason)
	}
}

func TestConversationReplyAnchorLetsParticipantJoin(t *testing.T) {
	m := NewManager(ManagerConfig{})
	now := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	m.RecordConversationResponse("channel", "agent-response", now)

	allowed, reason := m.AdmitConversationFollowup("channel", "user-b", "agent-response", now.Add(time.Minute))
	if !allowed || reason != ConversationLeaseReasonReply {
		t.Fatalf("reply admission = (%v, %q)", allowed, reason)
	}
	if allowed, _ := m.AdmitConversationFollowup("channel", "user-c", "untracked", now.Add(time.Minute)); allowed {
		t.Fatal("untracked reply admitted a new participant")
	}
}

func TestPauseAndClearRemoveConversationLease(t *testing.T) {
	m := NewManager(ManagerConfig{})
	now := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	m.ActivateConversation("channel", "user", true, now)
	m.Pause("channel")
	if status := m.ConversationLeaseStatus("channel", now); status != (ConversationLeaseStatus{}) {
		t.Fatalf("paused lease status = %+v", status)
	}

	m.OpenConversationRoom("thread", now)
	m.ClearConversationLease("thread")
	if status := m.ConversationLeaseStatus("thread", now); status != (ConversationLeaseStatus{}) {
		t.Fatalf("cleared lease status = %+v", status)
	}
}

func TestStopAllRemovesConversationLeases(t *testing.T) {
	m := NewManager(ManagerConfig{})
	now := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	m.ActivateConversation("channel", "user", true, now)

	m.StopAll()
	m.ActivateConversation("channel", "late-user", true, now)

	if status := m.ConversationLeaseStatus("channel", now); status != (ConversationLeaseStatus{}) {
		t.Fatalf("stopped manager lease status = %+v", status)
	}
}

func TestConversationLeaseStatusContainsNoActorIdentifiers(t *testing.T) {
	m := NewManager(ManagerConfig{})
	now := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	m.ActivateConversation("thread", "user", true, now)
	m.RecordConversationResponse("thread", "message", now)

	status := m.ConversationLeaseStatus("thread", now.Add(time.Minute))
	if !status.RoomActive || status.Participants != 1 || status.ReplyAnchors != 1 || status.Remaining != ConversationLeaseTTL-time.Minute {
		t.Fatalf("status = %+v", status)
	}
}
