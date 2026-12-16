package web

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/wari-sul/oryn-desk/internal/ai"
)

func TestFollowUpsListsActionItemsOnly(t *testing.T) {
	got := followUps([]ai.ToolCall{
		{Name: "get_reservation"},
		{Name: "create_action_item", Arguments: json.RawMessage(`{"kind":"info","title":"Confirm square footage"}`)},
		{Name: "create_action_item"},
	})
	if want := []string{"Confirm square footage", "Follow up with guest"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("followUps = %q, want %q", got, want)
	}
}
