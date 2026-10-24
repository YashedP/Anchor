package model_test

import (
	"testing"
	"time"

	"github.com/YashedP/Anchor/internal/model"
	"github.com/YashedP/Anchor/internal/timestamp"
)

func TestAutomationRefreshStatusDerivesScheduleLifecycle(t *testing.T) {
	t.Parallel()

	next := timestamp.From(time.Date(2026, time.July, 31, 12, 0, 0, 0, time.UTC))
	tests := []struct {
		name      string
		state     model.AutomationState
		nextDueAt *timestamp.Time
		want      model.AutomationStatus
	}{
		{name: "active", state: model.AutomationStateActive, nextDueAt: &next, want: model.AutomationStatusActive},
		{name: "ended", state: model.AutomationStateActive, want: model.AutomationStatusEnded},
		{name: "paused with future run", state: model.AutomationStatePaused, nextDueAt: &next, want: model.AutomationStatusPaused},
		{name: "paused without future run", state: model.AutomationStatePaused, want: model.AutomationStatusPaused},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			automation := &model.Automation{State: test.state, NextDueAt: test.nextDueAt}

			automation.RefreshStatus()

			if automation.Status != test.want {
				t.Fatalf("Status = %q, want %q", automation.Status, test.want)
			}
		})
	}
}
