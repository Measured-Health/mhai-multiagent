package queries

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

// A consultation with any purged turn is closed (text_deleted), whatever
// is left of its window or limits; one still running stays busy until it
// ends (the purge never touches a thread in flight).
func TestStateOfPurged(t *testing.T) {
	now := time.Now()
	s := Settings{Stored: "clarify_and_follow_ups", Effective: "clarify_and_follow_ups", FollowUps: 5, ClarifyRounds: 2,
		ClarifyItems: 3, OpenHours: 24, TurnsPerHour: 30}
	answer := "answer"
	pass := "PASS"
	root := turnRow{id: uuid.New(), kind: "question", status: "completed", outcome: &answer, decision: &pass,
		createdAt: now.Add(-time.Hour)}
	if st := stateOf([]turnRow{root}, s, true, now, "v1"); st.state != "open" {
		t.Fatalf("before: %+v", st)
	}
	root.purged = true
	st := stateOf([]turnRow{root}, s, true, now, "v1")
	if st.state != "closed" || st.closedReason != "text_deleted" || st.canFollowUp || st.canAnswerClarif {
		t.Errorf("purged root: %+v", st)
	}
	later := turnRow{id: uuid.New(), turnNo: 1, kind: "follow_up", status: "completed", outcome: &answer, decision: &pass,
		createdAt: now, purged: true}
	root.purged = false
	if st := stateOf([]turnRow{root, later}, s, true, now, "v1"); st.closedReason != "text_deleted" {
		t.Errorf("purged later turn: %+v", st)
	}
}
