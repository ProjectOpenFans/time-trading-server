package conversation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/files"
	"time-trading-server/internal/llm"
	"time-trading-server/internal/profile"
)

func messageCount(t *testing.T, s *Service, id int64) int {
	t.Helper()
	var count int
	if err := s.db.QueryRow("SELECT count(*) FROM conversation_messages WHERE conversation_id=?", id).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func commandModel(t *testing.T, s *Service, name, output string) {
	t.Helper()
	connectModel(t, s, func(_ context.Context, req llm.Request) (llm.Result, error) {
		role, _ := readModelMessage(t, req.Messages[len(req.Messages)-1])
		if role == "tool" {
			return modelAnswer(output), nil
		}
		return requestLookup(t, name), nil
	})
}

func TestPanelReplyExplainsCommittedActionOnce(t *testing.T) {
	s, _, actor := conversationDB(t)
	id := openChat(t, s, actor, BuyRequest).Conversation.ID
	calls := 0
	catalog, err := agent.LoadCatalog(agent.NewRegistry(nil, time.Now))
	if err != nil {
		t.Fatal(err)
	}
	s.UseAgents(agent.NewRuntime(catalog, chatModel(func(_ context.Context, req llm.Request) (llm.Result, error) {
		calls++
		_, facts := readModelMessage(t, req.Messages[len(req.Messages)-1])
		if len(req.Tools) != 0 || !strings.Contains(facts, "作品交流") || messageCount(t, s, id) != 2 {
			t.Fatal(facts)
		}
		return modelAnswer(`{"reply":"我把这次交流的标题记下了。"}`), nil
	})))
	a := ActionInput{"form", "edit_draft", json.RawMessage(`{"title":"作品交流"}`)}
	for range 2 {
		result, err := s.Act(t.Context(), actor, id, a)
		if err != nil || result.Reply == nil || *result.Reply.ReplyToID != result.Message.ID || result.Reply.Text != "我把这次交流的标题记下了。" {
			t.Fatal(result, err)
		}
	}
	if calls != 1 || messageCount(t, s, id) != 2 {
		t.Fatal(calls)
	}
}

func TestVerbalPublishKeepsEditsUntilReady(t *testing.T) {
	s, db, actor := conversationDB(t)
	id := openChat(t, s, actor, BuyRequest).Conversation.ID
	commandModel(t, s, agent.PublishBuyRequest, `{"reply":"提交中","pricing":{"expected_total_price_cents":50000,"confirm":true}}`)
	failed := sendTurn(t, s, actor, id, "budget", "预算改成五百，确认价格并发出")
	early := draftCard(t, failed.PinnedCards)
	if early.Status != buyrequest.Draft || *early.ExpectedTotalPriceCents != 50000 || !strings.Contains(failed.Reply.Text, "标题") {
		t.Fatal(early, failed.Reply)
	}
	start := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Minute)
	out := fmt.Sprintf(`{"reply":"提交中","draft_changes":{"title":"作品交流","details":"聊摄影","meeting_mode":"online"},"time_selection":{"confirm":true,"time_windows":[{"start_at":%q,"end_at":%q}]}}`, start.Format(time.RFC3339), start.Add(time.Hour).Format(time.RFC3339))
	commandModel(t, s, agent.PublishBuyRequest, out)
	in := SendInput{ClientMessageID: "publish", Text: "补上摄影交流主题，确认选中的时间并发出"}
	sent, err := s.Send(t.Context(), actor, id, in)
	if err != nil || sent.Reply == nil {
		t.Fatal(sent, err)
	}
	done := draftCard(t, sent.PinnedCards)
	if done.Status != buyrequest.Published || done.Title != "作品交流" || !done.PublishedTerms.PricingConfirmed || !done.PublishedTerms.TimeConfirmed {
		t.Fatal(done)
	}
	replayed, err := s.Send(t.Context(), actor, id, in)
	if err != nil || replayed.Reply.ID != sent.Reply.ID {
		t.Fatal(replayed, err)
	}
	var n int
	if err := db.QueryRow("SELECT count(*) FROM buy_request_publications WHERE buy_request_id=?", done.ID).Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
}

func chosenFile(t *testing.T, db *sql.DB, owner int64, id, purpose, state string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO media_files(id,object_key,owner_id,purpose,name,content_type,size_bytes,state,created_at) VALUES(?,?,?,?,?,'image/png',100,?,1)`, id, id, owner, purpose, "山景.png", state)
	if err != nil {
		t.Fatal(err)
	}
}

func TestVerbalSellerSaveUsesSelectedFilesAndReturnsReceipt(t *testing.T) {
	s, db, actor, id := setupSeller(t)
	chosenFile(t, db, actor.UserID, "photo", files.Portfolio, "ready")
	chosenFile(t, db, actor.UserID, "face", files.Avatar, "ready")
	output := `{"reply":"我来保存。","profile_changes":{"nickname":"林林","city":"深圳","gender":"male","avatar_file_id":"face","bio":"街头摄影","expected_hourly_rate_cents":35000,"attachment_file_ids":["photo"],"trading_preferences":["优先周末"]}}`
	commandModel(t, s, agent.SaveSellerProfile, output)
	in := SendInput{ClientMessageID: "save", Text: "按刚选的头像和作品改资料，保存。", FileIDs: []string{"face", "photo"}}
	r, err := s.Send(t.Context(), actor, id, in)
	if err != nil || r.Reply == nil || len(r.PinnedCards) != 0 || !strings.Contains(r.Reply.Text, "保存") {
		t.Fatal(r, err)
	}
	p, err := profile.NewService(db).GetByUserID(t.Context(), actor.UserID)
	if err != nil || p.Nickname != "林林" || p.City != "深圳" || p.Gender != "male" || *p.AvatarFileID != "face" || p.Handle != "QIU" {
		t.Fatal(p, err)
	}
	l, err := profile.NewService(db).GetListing(t.Context(), actor.UserID)
	if err != nil || l.Bio != "街头摄影" || *l.ExpectedHourlyRateCents != 35000 || !slices.Equal(files.IDs(l.Attachments), []string{"photo"}) || !slices.Equal(l.TradingPreferences, []string{"优先周末"}) {
		t.Fatal(l, err)
	}
	for _, method := range []func() (SendResult, error){func() (SendResult, error) { return s.Send(t.Context(), actor, id, in) }, func() (SendResult, error) { return s.Retry(t.Context(), actor, id, r.Message.ID) }} {
		replay, err := method()
		if err != nil || replay.Reply.ID != r.Reply.ID || replay.Reply.Text != r.Reply.Text {
			t.Fatal(replay, err)
		}
	}
	in.FileIDs = nil
	if _, err := s.Send(t.Context(), actor, id, in); !errors.Is(err, ErrMessageConflict) {
		t.Fatal(err)
	}
	if _, err := s.Get(t.Context(), actor, id); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestFileSelectionAndAgentBindingAreScopedToConversation(t *testing.T) {
	s, db, actor := conversationDB(t)
	id := openChat(t, s, actor, BuyRequest).Conversation.ID
	chosenFile(t, db, actor.UserID, "mine", files.Trade, "ready")
	chosenFile(t, db, actor.UserID, "pending", files.Trade, "pending")
	chosenFile(t, db, actor.UserID, "profile", files.Portfolio, "ready")
	var other int64
	if err := db.QueryRow("INSERT INTO users(email,password_hash,created_at,updated_at) VALUES('file-owner@example.test','test',1,1) RETURNING id").Scan(&other); err != nil {
		t.Fatal(err)
	}
	chosenFile(t, db, other, "other", files.Trade, "ready")
	for _, fileID := range []string{"pending", "profile", "other"} {
		if _, err := s.Send(t.Context(), actor, id, SendInput{ClientMessageID: "file", Text: "加这个", FileIDs: []string{fileID}}); !errors.Is(err, files.ErrInvalid) {
			t.Fatal(fileID, err)
		}
	}
	connectModel(t, s, func(_ context.Context, req llm.Request) (llm.Result, error) {
		return modelAnswer(`{"reply":"好的","draft_changes":{"attachment_file_ids":["mine"]}}`), nil
	})
	no := sendTurn(t, s, actor, id, "guess", "加入一份附件")
	if len(draftCard(t, no.PinnedCards).Attachments) != 0 {
		t.Fatal("unselected file was bound")
	}
	in := SendInput{ClientMessageID: "selected", Text: "加入山景", FileIDs: []string{"mine"}}
	yes, err := s.Send(t.Context(), actor, id, in)
	if err != nil || yes.Reply == nil || !slices.Equal(files.IDs(draftCard(t, yes.PinnedCards).Attachments), in.FileIDs) {
		t.Fatal(yes, err)
	}
}

func TestPublishRequiresAnInstructionOrCurrentConfirmation(t *testing.T) {
	s, _, actor := conversationDB(t)
	id := openChat(t, s, actor, BuyRequest).Conversation.ID
	act(t, s, actor, id, "draft", "edit_draft", draftForPublication("摄影交流", 50000))
	commandModel(t, s, agent.PublishBuyRequest, `{"reply":"我来提交。"}`)
	for i, text := range []string{"确认", "先别发", "好", "能发了吗？"} {
		result := sendTurn(t, s, actor, id, fmt.Sprint(i), text)
		if draftCard(t, result.PinnedCards).Status != buyrequest.Draft {
			t.Fatalf("%s published the draft", text)
		}
	}
	result := sendTurn(t, s, actor, id, "yes", "确认")
	if draftCard(t, result.PinnedCards).Status != buyrequest.Published {
		t.Fatal(result.Reply.Text)
	}
}

func TestObsoleteSellerConfirmationAndExternalEdit(t *testing.T) {
	s, db, actor, id := setupSeller(t)
	connectModel(t, s, func(context.Context, llm.Request) (llm.Result, error) {
		return modelAnswer(`{"reply":"要保存这份预览吗？","profile_changes":{"bio":"约拍人像"},"awaiting_confirmation":"save_seller_profile"}`), nil
	})
	sendTurn(t, s, actor, id, "ask", "把简介改成约拍人像")
	count := messageCount(t, s, id)
	rate := int64(60000)
	if _, err := profile.NewService(db).UpdateListing(t.Context(), actor.UserID, profile.ListingPatch{ExpectedHourlyRateCents: &rate}); err != nil {
		t.Fatal(err)
	}
	if messageCount(t, s, id) != count {
		t.Fatal("off-page listing edit appended a message")
	}
	commandModel(t, s, agent.SaveSellerProfile, `{"reply":"我来保存。"}`)
	got := sendTurn(t, s, actor, id, "yes", "好")
	if len(got.PinnedCards) != 1 || !strings.Contains(got.Reply.Text, "预览") {
		t.Fatal(got.Reply)
	}
	panel := sellerPanel(t, s, actor, id)
	if panel.Current.Bio == "约拍人像" || panel.Preview.Bio != "约拍人像" || panel.Preview.ExpectedHourlyRateCents != rate {
		t.Fatal(panel)
	}
}

func TestPanelFailureExplainedWithoutApplyingPartialWrites(t *testing.T) {
	s, _, actor := conversationDB(t)
	room := openChat(t, s, actor, BuyRequest)
	id := room.Conversation.ID
	in := ActionInput{"publish", "publish_buy_request", versionData(t, room.PinnedCards)}
	for range 2 {
		failure, err := s.Act(t.Context(), actor, id, in)
		if !errors.Is(err, buyrequest.ErrTitle) || failure.Reply == nil || *failure.Reply.ReplyToID != failure.Message.ID || !strings.Contains(failure.Reply.Text, "标题") {
			t.Fatal(failure.Reply, err)
		}
	}
	if messageCount(t, s, id) != 2 {
		t.Fatal("duplicate failed operation")
	}
	updated := act(t, s, actor, id, "fix", "edit_draft", draftForPublication("交流", 50000))
	in.Data = versionData(t, updated.PinnedCards)
	result, err := s.Act(t.Context(), actor, id, in)
	if err != nil || result.Reply == nil || draftCard(t, result.PinnedCards).Status != buyrequest.Published {
		t.Fatal(result.Reply, err)
	}
}

func TestInFlightPublishCannotSubmitAChangedDraft(t *testing.T) {
	s, _, actor := conversationDB(t)
	id := openChat(t, s, actor, BuyRequest).Conversation.ID
	act(t, s, actor, id, "base", "edit_draft", draftForPublication("摄影交流", 50000))
	started, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	t.Cleanup(release)
	var first sync.Once
	connectModel(t, s, func(ctx context.Context, req llm.Request) (llm.Result, error) {
		role, _ := readModelMessage(t, req.Messages[len(req.Messages)-1])
		if role == "tool" {
			return modelAnswer(`{"reply":"我来提交。"}`), nil
		}
		first.Do(func() {
			close(started)
			select {
			case <-resume:
			case <-ctx.Done():
			}
		})
		return requestLookup(t, agent.PublishBuyRequest), nil
	})
	type response struct {
		result SendResult
		err    error
	}
	done := make(chan response, 1)
	go func() {
		result, err := s.Send(t.Context(), actor, id, SendInput{ClientMessageID: "submit", Text: "现在发出这张买单"})
		done <- response{result, err}
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("agent did not receive the publish request")
	}
	act(t, s, actor, id, "price", "edit_pricing", `{"expected_total_price_cents":80000}`)
	release()
	got := <-done
	if got.err != nil || got.result.Reply == nil {
		t.Fatal(got.err)
	}
	current := draftCard(t, got.result.PinnedCards)
	if current.Status != buyrequest.Draft || *current.ExpectedTotalPriceCents != 80000 || !strings.Contains(got.result.Reply.Text, "核对") {
		t.Fatal(current, got.result.Reply.Text)
	}
}

func TestShortAnswerConfirmsThePriceAskedByThePanelReply(t *testing.T) {
	s, _, actor := conversationDB(t)
	id := openChat(t, s, actor, BuyRequest).Conversation.ID
	catalog, err := agent.LoadCatalog(agent.NewRegistry(nil, time.Now))
	if err != nil {
		t.Fatal(err)
	}
	s.UseAgents(agent.NewRuntime(catalog, chatModel(func(_ context.Context, req llm.Request) (llm.Result, error) {
		if len(req.Tools) == 0 {
			return modelAnswer(`{"reply":"总预算是 500 元，要确认这个价格吗？","awaiting_confirmation":"confirm_pricing"}`), nil
		}
		_, snapshot := readModelMessage(t, req.Messages[len(req.Messages)-2])
		if !strings.Contains(snapshot, `"awaiting_confirmation":"confirm_pricing"`) {
			t.Fatal(snapshot)
		}
		return modelAnswer(`{"reply":"总预算已确认。","pricing":{"confirm":true}}`), nil
	})))
	act(t, s, actor, id, "price", "edit_pricing", `{"expected_total_price_cents":50000}`)
	confirmed := sendTurn(t, s, actor, id, "ok", "好")
	var editor buyrequest.Editor
	if err := json.Unmarshal(confirmed.PinnedCards[0].Data, &editor); err != nil || !editor.Pricing.Confirmed {
		t.Fatal(editor, err)
	}
}
