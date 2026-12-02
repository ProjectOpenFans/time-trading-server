package httpapi

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestProfileHandleFlow(t *testing.T) {
	router, _ := authRouter(t, false)
	const availability = "/api/handles/availability"
	checkAvailable := func(handle string, want bool) {
		t.Helper()
		resp := profileRequest(router, http.MethodGet, availability+"?handle="+handle, "", nil, "")
		var body map[string]bool
		if err := json.Unmarshal(resp.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if resp.Code != 200 || !reflect.DeepEqual(body, map[string]bool{"available": want}) {
			t.Fatalf("checking %q: got %d %s, want available=%t", handle, resp.Code, resp.Body.String(), want)
		}
	}
	checkAvailable("toM7", true)
	owner, _ := profileAccountWithHandle(t, router, "owner@example.com", "Tom7")
	created := expectProfile(t, profileRequest(router, http.MethodGet, ownProfilePath, "", owner, ""), 200)
	if created.Handle != "TOM7" {
		t.Fatalf("created handle = %q", created.Handle)
	}
	checkAvailable("tom7", false)
	checkAvailable("Tom", true)
	expectAuthError(t, authRequest(router, "POST", "register", registrationBody("other@example.com", "tOM7"), nil, ""), 409, "handle_taken")
	other, _ := profileAccountWithHandle(t, router, "other@example.com", "OTHER")
	updateBody := strings.Replace(secondProfileBody, `"MING"`, `"tOM7"`, 1)
	expectAuthError(t, profileRequest(router, http.MethodPut, ownProfilePath, updateBody, other, ""), 409, "handle_immutable")
	updated := expectProfile(t, profileRequest(router, http.MethodPut, ownProfilePath, updateBody, owner, ""), 200)
	if updated.Handle != created.Handle || updated.Nickname == created.Nickname {
		t.Fatalf("profile update = %+v", updated)
	}
	expectAuthError(t, profileRequest(router, http.MethodPut, ownProfilePath, firstProfileBody, owner, ""), 409, "handle_immutable")
	stored := expectProfile(t, profileRequest(router, http.MethodGet, ownProfilePath, "", owner, ""), 200)
	if !reflect.DeepEqual(stored, updated) {
		t.Fatalf("profile after rejected rename = %+v, want %+v", stored, updated)
	}
	checkAvailable("MING", true)
	for _, query := range []string{"", "?handle=123", "?handle=%ZZ", "?handle=Tom7&handle=Tom", "?handle=Tom7&extra=1"} {
		expectAuthError(t, profileRequest(router, http.MethodGet, availability+query, "", nil, ""), 400, "invalid_request")
	}
	for _, body := range []string{
		strings.Replace(firstProfileBody, `"handle":"MING",`, "", 1),
		strings.Replace(firstProfileBody, `"MING"`, `"007"`, 1),
	} {
		expectAuthError(t, profileRequest(router, http.MethodPut, ownProfilePath, body, other, ""), 400, "invalid_request")
	}
}
