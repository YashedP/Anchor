package model_test

import (
	"slices"
	"testing"

	"github.com/YashedP/Anchor/internal/model"
)

func TestNormalizeAPIKeyActionsAcceptsAnchorProductActions(t *testing.T) {
	t.Parallel()

	actions, err := model.NormalizeAPIKeyActions([]string{
		string(model.APIActionNotificationsCreate),
		string(model.APIActionAnchorManage),
		string(model.APIActionAnchorRead),
		string(model.APIActionAnchorRead),
	})
	if err != nil {
		t.Fatalf("NormalizeAPIKeyActions() error = %v", err)
	}

	for _, action := range []model.APIAction{
		model.APIActionAnchorRead,
		model.APIActionAnchorManage,
		model.APIActionNotificationsCreate,
	} {
		if !slices.Contains(actions, action) {
			t.Errorf("NormalizeAPIKeyActions() = %#v, missing %q", actions, action)
		}
	}

	if len(actions) != 3 {
		t.Fatalf("NormalizeAPIKeyActions() = %#v, want three unique actions", actions)
	}
}
