package workbuddy_test

import (
	"testing"

	"cpa-workbuddy/internal/workbuddy"
)

// relaxChatAdmission keeps functional chat tests focused on protocol behavior.
// Admission behavior itself is covered by the dedicated admission tests.
func relaxChatAdmission(t *testing.T, s *workbuddy.Service) {
	t.Helper()
	cfg := s.Config()
	cfg.ChatGlobalConcurrency = 64
	cfg.ChatAuthConcurrency = 8
	cfg.ChatSessionConcurrency = 1
	cfg.ChatGlobalPerMinute = 120
	cfg.ChatAuthPerMinute = 32
	cfg.ChatGlobalPerHour = 3600
	cfg.ChatAuthPerHour = 600
	cfg.ChatSessionPerHour = 120
	if err := s.UpdateConfig(cfg); err != nil {
		t.Fatalf("relax chat admission: %v", err)
	}
}
