package main

import (
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/profile"
	"time-trading-server/internal/sellerprofile"
)

const profileCommandsPath = "/api/profile/commands"

func TestProfileCommandHTTPCommitsOrReturnsOneReminder(t *testing.T) {
	calls := 0
	useHomeModel(t, func(raw json.RawMessage) any {
		calls++
		var in agent.ProfileFixInput
		if err := json.Unmarshal(raw, &in); err != nil || in.Profile.Nickname == "" || in.BeijingDates == "" {
			t.Error("missing owner context", err)
		}
		switch in.Text {
		case "改城市和简介":
			return map[string]any{"city": "北京", "bio": "帮人做产品", "handoff": false}
		case "我的时间定多少钱合适":
			if in.Profile.City != "北京" || strings.Contains(string(raw), "改城市和简介") {
				t.Error("one-shot context", string(raw))
			}
			return map[string]any{"handoff": true}
		default:
			t.Errorf("unexpected model input %q", in.Text)
			return map[string]any{"handoff": true}
		}
	})
	withAPIConsoleSession(t, func(h http.Handler, owner *http.Cookie) {
		call := func(path string, body any, cookie *http.Cookie, code int) sellerprofile.CommandResult {
			t.Helper()
			r := serverRequest(t.Context(), h, "POST", path, mustHomeJSON(t, body), cookie)
			var out sellerprofile.CommandResult
			if r.Code != code || json.Unmarshal(r.Body.Bytes(), &out) != nil {
				t.Fatal(r.Code, r.Body)
			}
			return out
		}
		edit := sellerprofile.CommandInput{ClientCommandID: "one", Text: "改城市和简介"}
		call(profileCommandsPath, edit, nil, 401)
		call(profileCommandsPath, map[string]any{"client_command_id": "x", "text": "改资料", "user_id": 2}, owner, 400)
		r := call(profileCommandsPath, edit, owner, 200)
		if r.Status != "applied" || r.UndoID != "one" || r.Handoff || !slices.Equal(r.ChangedFields, []string{"城市", "简介"}) {
			t.Fatal(r)
		}
		call(profileCommandsPath, edit, owner, 200)
		if calls != 1 {
			t.Fatal("retry invoked model", calls)
		}
		r = call(profileCommandsPath, sellerprofile.CommandInput{ClientCommandID: "two", Text: "我的时间定多少钱合适"}, owner, 200)
		if r.Status != "reminder" || !r.Handoff || r.UndoID != "" {
			t.Fatal(r)
		}
		listing := serverRequest(t.Context(), h, "GET", "/api/listing", "", owner)
		var result struct{ Listing profile.Listing }
		if json.Unmarshal(listing.Body.Bytes(), &result) != nil || result.Listing.ValuationStatus != "pending" || result.Listing.Bio != "帮人做产品" {
			t.Fatal(listing.Body)
		}
		r = call(profileCommandsPath+"/undo", sellerprofile.UndoInput{ClientCommandID: "one"}, owner, 200)
		if r.Status != "undone" || calls != 2 {
			t.Fatal(r, calls)
		}
	})
}

func TestProfileCommandLive(t *testing.T) {
	if os.Getenv("PROFILE_COMMAND_LIVE") != "1" {
		t.Skip("set PROFILE_COMMAND_LIVE=1 to use the configured model")
	}
	withAPIConsoleSession(t, func(h http.Handler, owner *http.Cookie) {
		cases := []struct {
			text    string
			fields  []string
			handoff bool
		}{
			{"加个标签：带过10人的产品团队。挂牌价调到1200，低于800的单不用叫我", []string{"标签", "时价", "交易倾向"}, false},
			{"昵称改成阿诚，城市改成北京，帮我按标签重写一句简介", []string{"昵称", "城市", "简介"}, false},
			{"周四下午也有空", []string{"时间"}, false},
			{"时价改成1500，这个价会不会太高", []string{"时价"}, true},
			{"我的时间定多少钱合适", nil, true},
			{"价格调高一点", nil, true},
		}
		for i, c := range cases {
			t.Run(c.text, func(t *testing.T) {
				body := sellerprofile.CommandInput{ClientCommandID: []string{"multi", "identity", "once", "mixed", "ask", "ambiguous"}[i], Text: c.text}
				resp := serverRequest(t.Context(), h, "POST", profileCommandsPath, mustHomeJSON(t, body), owner)
				var r sellerprofile.CommandResult
				if resp.Code != 200 || json.Unmarshal(resp.Body.Bytes(), &r) != nil || r.Handoff != c.handoff || !slices.Equal(r.ChangedFields, c.fields) {
					t.Fatal(resp.Code, resp.Body)
				}
				if i == 2 && !strings.Contains(r.Receipt, "仅这一次") {
					t.Fatal(r)
				}
				t.Log(r.Receipt)
			})
		}
		t.Run("头像与照片", func(t *testing.T) {
			login := serverRequest(t.Context(), h, "POST", "/api/auth/login", `{"email":"photo-seller@example.test","password":"time-trading-demo"}`, nil)
			if login.Code != 200 {
				t.Fatal(login.Body)
			}
			photographer := login.Result().Cookies()[0]
			for i, c := range []struct {
				msg         string
				files, want []string
			}{
				{"性别改成女，把选中的新头像设为头像，再把选中的新照片加到作品第一张，原来的照片保留。", []string{"sample-profile-face", "sample-profile-photo"}, []string{"性别", "头像", "照片"}},
				{"把第二张照片删掉，简介清空。", nil, []string{"简介", "照片"}},
			} {
				body := sellerprofile.CommandInput{ClientCommandID: []string{"new-media", "remove-photo"}[i], Text: c.msg, SelectedFileIDs: c.files}
				raw := serverRequest(t.Context(), h, "POST", profileCommandsPath, mustHomeJSON(t, body), photographer)
				var r sellerprofile.CommandResult
				if raw.Code != 200 || json.Unmarshal(raw.Body.Bytes(), &r) != nil || r.Status != "applied" || !slices.Equal(r.ChangedFields, c.want) {
					t.Fatal(raw.Code, raw.Body)
				}
				t.Log(r.Receipt)
			}
			raw := serverRequest(t.Context(), h, "GET", "/api/profile", "", photographer)
			var got struct{ Profile profile.Profile }
			if json.Unmarshal(raw.Body.Bytes(), &got) != nil || got.Profile.AvatarFileID == nil || *got.Profile.AvatarFileID != "sample-profile-face" || len(got.Profile.Attachments) != 1 || got.Profile.Attachments[0].FileID != "sample-profile-photo" {
				t.Fatal(raw.Body)
			}
		})

	})
}
