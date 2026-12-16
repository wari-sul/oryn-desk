package main

import (
	"testing"

	"github.com/wari-sul/oryn-desk/internal/events"
)

// Review 14: several draft consumers run concurrently so one slow AI call
// does not block every tenant; other job kinds stay single-consumer.
func TestWorkerCountsDraftConcurrency(t *testing.T) {
	if got := workerCountFor(events.JobGenerateDraft); got < 3 {
		t.Errorf("draft workers = %d, want at least 3 concurrent consumers", got)
	}
	for _, kind := range []string{events.JobSyncIntegration, events.JobSendMessage} {
		if got := workerCountFor(kind); got != 1 {
			t.Errorf("%s workers = %d, want 1", kind, got)
		}
	}
}
