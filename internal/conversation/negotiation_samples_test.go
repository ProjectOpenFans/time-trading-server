package conversation

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/booking"
	"time-trading-server/internal/files"
	"time-trading-server/internal/llm"
)

type roomExpect struct {
	Has      []string
	Lacks    []string
	Equals   map[string]any
	Includes map[string][]string
	Excludes map[string][]string
	MaxChars map[string]int `json:"max_chars"`
}

func (e roomExpect) check(t *testing.T, out map[string]any) {
	t.Helper()
	value := func(path string) any {
		var result any = out
		for _, part := range strings.Split(path, ".") {
			fields, _ := result.(map[string]any)
			result = fields[part]
		}
		return result
	}
	for _, path := range e.Has {
		if value(path) == nil {
			t.Errorf("missing %s", path)
		}
	}
	for _, path := range e.Lacks {
		if value(path) != nil {
			t.Errorf("unexpected %s = %v", path, value(path))
		}
	}
	for path, want := range e.Equals {
		if value(path) != want {
			t.Errorf("%s = %v, want %v", path, value(path), want)
		}
	}
	for path, words := range e.Includes {
		for _, word := range words {
			if !strings.Contains(fmt.Sprint(value(path)), word) {
				t.Errorf("%s missing %q", path, word)
			}
		}
	}
	for path, words := range e.Excludes {
		for _, word := range words {
			if strings.Contains(fmt.Sprint(value(path)), word) {
				t.Errorf("%s contains %q", path, word)
			}
		}
	}
	for path, max := range e.MaxChars {
		if n := utf8.RuneCountInString(fmt.Sprint(value(path))); n > max {
			t.Errorf("%s length %d > %d", path, n, max)
		}
	}
}

func liveRoomRuntime(t *testing.T) *agent.Runtime {
	t.Helper()
	if os.Getenv("NEGOTIATION_LIVE") != "1" {
		t.Skip("set NEGOTIATION_LIVE=1 to run with the configured model")
	}
	client, err := llm.NewClient(os.Getenv("LLM_BASE_URL"), os.Getenv("LLM_API_KEY"), os.Getenv("LLM_MODEL"))
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := agent.LoadCatalog(agent.NewRegistry(nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	return agent.NewRuntime(catalog, client)
}

func TestNegotiationWorkbenchSamples(t *testing.T) {
	runtime := liveRoomRuntime(t)
	raw, err := os.ReadFile("testdata/contract-room.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases struct {
		All     roomExpect `json:"expect_all"`
		Samples []struct {
			Name   string
			Input  map[string]any
			Expect roomExpect
		}
	}
	if err = json.Unmarshal(raw, &cases); err != nil || len(cases.Samples) != 35 {
		t.Fatal(len(cases.Samples), err)
	}
	for _, sample := range cases.Samples {
		t.Run(sample.Name, func(t *testing.T) {
			t.Parallel()
			message, _ := sample.Input["message"].(string)
			if message == "" {
				message = "请解读这一版合同。"
			}
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
			defer cancel()
			result, err := runRoomTurn(ctx, runtime, 1, nil, workbenchFacts(t, sample.Input), message)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			var out map[string]any
			if err = json.Unmarshal(raw, &out); err != nil {
				t.Fatal(err)
			}
			cases.All.check(t, out)
			sample.Expect.check(t, out)
			if t.Failed() {
				t.Log(string(raw))
			}
		})
	}
}

func TestNegotiationLiveBooking(t *testing.T) {
	runtime := liveRoomRuntime(t)
	f := newTradeFixture(t)
	f.chats.UseAgents(runtime)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	seller := f.b.Detail(f.seller.UserID).NegotiationConversationID
	buyer := f.b.Detail(f.buyer.UserID).NegotiationConversationID
	proposal, err := f.chats.Send(ctx, f.seller, seller, SendInput{ClientMessageID: "offer", Text: "请把时价改到每小时73元，其他条款不动，直接发给买家。"})
	b := currentRoomBooking(t, f)
	if err != nil || proposal.Reply == nil || len(b.Versions) != 2 || !b.SellerAccepted || b.Versions[1].Terms.HourlyRateCents != 7300 {
		t.Fatal(proposal, b.Versions, err)
	}
	accept, err := f.chats.Send(ctx, f.buyer, buyer, SendInput{ClientMessageID: "accept", Text: "我接受第2版，打开接受并付款。"})
	if err != nil || accept.Reply == nil || len(accept.Reply.Cards) != 1 || accept.Reply.Cards[0].Type != "contract_payment_confirmation" || currentRoomBooking(t, f).BuyerAccepted {
		t.Fatal(accept, err)
	}
}

func workbenchFacts(t *testing.T, input map[string]any) map[string]any {
	t.Helper()
	f := maps.Clone(input)
	delete(f, "message")
	role := booking.Role(f["role"].(string))
	peer := booking.Buyer
	if role == booking.Buyer {
		peer = booking.Seller
	}
	now, err := time.ParseInLocation(time.DateOnly, strings.Fields(input["today"].(string))[0], roomZone)
	if err != nil {
		t.Fatal(err)
	}
	f["server_time"] = now
	decodeVersion := func(value any) booking.ContractVersion {
		data := value.(map[string]any)
		terms := maps.Clone(data)
		attachments, _ := terms["attachments"].([]any)
		delete(terms, "attachments")
		encoded, err := json.Marshal(terms)
		if err != nil {
			t.Fatal(err)
		}
		var v booking.ContractVersion
		if err = json.Unmarshal(encoded, &v.Terms); err != nil {
			t.Fatal(err)
		}
		for _, name := range attachments {
			v.Terms.Attachments = append(v.Terms.Attachments, files.File{Name: name.(string)})
		}
		v.VersionNo = int(data["version_no"].(float64))
		switch data["proposed_by"] {
		case "me":
			v.ProposedBy = role
		case "counterparty":
			v.ProposedBy = peer
		case "brokers":
			v.ProposedBy = booking.Broker
		}
		if v.VersionNo == 1 {
			v.ProposedBy = booking.Broker
		}
		if accepted, _ := data["counterparty_accepted"].(bool); accepted {
			if peer == booking.Buyer {
				v.AcceptedAt.Buyer = &now
			} else {
				v.AcceptedAt.Seller = &now
			}
		}
		return v
	}
	v := decodeVersion(input["contract"])
	versions := []booking.ContractVersion{}
	if prev := input["previous"]; prev != nil {
		versions = append(versions, decodeVersion(prev))
	}
	if input["status"] != "draft" || len(versions) == 0 {
		versions = append(versions, v)
	}
	f["counterparty_accepted"] = input["contract"].(map[string]any)["counterparty_accepted"]
	delete(f, "previous")
	addRoomVersions(f, versions, v.Terms, input["event"].(string))
	return f
}
