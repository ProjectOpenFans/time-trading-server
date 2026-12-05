package httpapi

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"time-trading-server/internal/calendar"
	"time-trading-server/internal/conversation"
	"time-trading-server/internal/sellerprofile"
)

func TestSellerSessionsPublishOnlyTheirStagedChanges(t *testing.T) {
	h, _, _ := conversationRouter(t)
	owner, ownerID := profileAccount(t, h, "seller-sessions@example.test")
	other, _ := profileAccount(t, h, "other-seller@example.test")
	input := sampleListingRequest()
	createTestListing(t, h, owner, input)
	first, firstPath := createOwnedConversation(t, h, conversation.TimeListing, owner)
	_, secondPath := createOwnedConversation(t, h, conversation.TimeListing, owner)
	submit := func(path, key, action, data string) conversation.ActionResult {
		t.Helper()
		body := fmt.Sprintf(`{"client_action_id":%q,"action":%q,"data":%s}`, key, action, data)
		return chatJSON[conversation.ActionResult](t, chatRequest(h, "POST", path+"/actions", body, owner), 200)
	}
	submit(firstPath, "tags", "edit_seller_preview", `{"tag_changes":{"add":["跑步"]}}`)
	submit(firstPath, "again", "edit_seller_preview", `{"tag_changes":{"add":["网球"],"remove":["跑步"]}}`)
	var initial sellerprofile.Editor
	if len(first.PinnedCards) != 1 || json.Unmarshal(first.PinnedCards[0].Data, &initial) != nil || len(initial.Current.Availabilities) != 1 {
		t.Fatal("initial seller panel", first)
	}
	remove := fmt.Sprintf(`{"tag_changes":{"add":["音乐"]},"availability_changes":[{"op":"remove","id":%d}]}`, initial.Current.Availabilities[0].ID)
	submit(secondPath, "edit", "edit_seller_preview", remove)
	for _, query := range []string{"", "?scene=time_listing"} {
		list := chatJSON[struct{ Items []conversation.Summary }](t, chatRequest(h, "GET", chatsPath+query, "", owner), 200)
		if len(list.Items) != 0 {
			t.Fatal("seller session appeared in history", query, list.Items)
		}
	}
	before := expectListing(t, chatRequest(h, "GET", listingPath, "", owner), 200)
	if !slices.Equal(before.Tags, input.Tags) {
		t.Fatal("staging changed listing", before.Tags)
	}
	slot := input.Availabilities[0].Slot
	publicCalendar := fmt.Sprintf("/api/users/%d/calendar", ownerID) + calendarQuery(slot.StartAt, slot.EndAt)
	checkSlots := func(want []calendar.Slot) {
		t.Helper()
		expectCalendarJSON(t, chatRequest(h, "GET", publicCalendar, ""), 200, map[string]any{"calendar": map[string]any{
			"user_id": ownerID, "from": slot.StartAt, "to": slot.EndAt, "available_slots": want, "available_minutes": calendar.TotalMinutes(want),
		}})
	}
	checkSlots([]calendar.Slot{slot})
	secondSave := submit(secondPath, "save", "save_seller_profile", `{}`)
	submit(firstPath, "save", "save_seller_profile", `{}`)
	replayed := submit(secondPath, "save", "save_seller_profile", `{}`)
	if secondSave.PinnedCards == nil || len(secondSave.PinnedCards) != 0 || !reflect.DeepEqual(replayed, secondSave) {
		t.Fatal("unexpected save acknowledgement", secondSave, replayed)
	}
	const save = `{"client_action_id":"save","action":"save_seller_profile","data":{}}`
	expectAuthError(t, chatRequest(h, "POST", secondPath+"/actions", save, other), 404, "conversation_not_found")
	for _, path := range []string{firstPath, secondPath} {
		expectAuthError(t, chatRequest(h, "GET", path, "", owner), 404, "conversation_not_found")
		expectAuthError(t, chatRequest(h, "GET", path+"/messages", "", owner), 404, "conversation_not_found")
		expectAuthError(t, chatRequest(h, "POST", path+"/messages", testMessage, owner), 404, "conversation_not_found")
	}
	after := expectListing(t, chatRequest(h, "GET", listingPath, "", owner), 200)
	if !slices.Equal(after.Tags, []string{"摄影", "网球"}) || *after.ExpectedHourlyRateCents != *before.ExpectedHourlyRateCents {
		t.Fatal("latest confirmed tags or untouched price", after)
	}
	public := expectProfile(t, chatRequest(h, "GET", fmt.Sprintf("/api/users/%d/profile", ownerID), ""), 200)
	if !slices.Equal(public.Tags, after.Tags) {
		t.Fatal("public profile tags", public.Tags)
	}
	checkSlots([]calendar.Slot{})
	fresh, path := createOwnedConversation(t, h, conversation.TimeListing, owner)
	var panel sellerprofile.Editor
	if err := json.Unmarshal(fresh.PinnedCards[0].Data, &panel); err != nil || fresh.PinnedCards[0].Version != "" ||
		panel.Pending != nil || len(panel.Current.Availabilities) != 0 || !slices.Equal(panel.Preview.Tags, after.Tags) || len(fresh.Messages.Items) != 0 {
		t.Fatal("new session", fresh, err)
	}
	submit(path, "discard-me", "edit_seller_preview", `{"tag_changes":{"add":["草稿"]}}`)
	deleteConversation(t, h, path, owner)
	expectAuthError(t, chatRequest(h, "POST", path+"/actions", save, owner), 404, "conversation_not_found")
	current := expectListing(t, chatRequest(h, "GET", listingPath, "", owner), 200)
	if !slices.Equal(current.Tags, after.Tags) {
		t.Fatal("discard published changes", current)
	}
}
