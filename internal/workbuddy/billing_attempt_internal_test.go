package workbuddy

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestDailySubmissionRefusesStaleReservation(t *testing.T) {
	w := dailyWriteSubmission{ledger: newWriteLedger(""), authID: "workbuddy-" + strings.Repeat("a", 64), action: "checkin"}
	rec := hostAuthRecord{Auth: AuthData{ID: w.authID}}
	reservedAt := time.Date(2026, 11, 30, 15, 59, 59, 0, time.UTC)
	if err := w.reserve(rec, reservedAt); err != nil {
		t.Fatal(err)
	}
	if err := w.markSent(reservedAt.Add(time.Second)); !errors.Is(err, errDailyBusinessDayChanged) || !w.sentAt.IsZero() {
		t.Fatalf("stale reservation: sent at %v, err %v", w.sentAt, err)
	}
	w.settle(w.result(DailyActionResult{}, errDailyBusinessDayChanged))
	if len(w.ledger.records) != 0 {
		t.Fatal("a request not sent must not leave an uncertain reservation")
	}
}
