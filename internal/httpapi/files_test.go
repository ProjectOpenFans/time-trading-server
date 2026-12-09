package httpapi

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"time-trading-server/internal/auth"
	"time-trading-server/internal/booking"
	"time-trading-server/internal/files"
)

type testObject struct {
	body []byte
	mime string
}

type testObjectStore struct {
	objects    map[string]testObject
	failDelete bool
}

func (s *testObjectStore) SignPut(_ context.Context, key string, _ files.Input) (string, error) {
	return "https://storage.example/" + key, nil
}

func (s *testObjectStore) Inspect(_ context.Context, key string) (int64, string, []byte, error) {
	o, ok := s.objects[key]
	if !ok {
		return 0, "", nil, files.ErrPending
	}
	return int64(len(o.body)), o.mime, o.body, nil
}

func (s *testObjectStore) Open(_ context.Context, key string) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(s.objects[key].body)), nil
}

func (s *testObjectStore) Download(_ context.Context, key, name string) (string, error) {
	return "https://storage.example/" + key + "?download=1", nil
}

func (s *testObjectStore) Delete(_ context.Context, key string) error {
	if s.failDelete {
		return errors.New("temporarily unavailable")
	}
	delete(s.objects, key)
	return nil
}

func mediaRouter(t *testing.T) (http.Handler, *sql.DB, *testObjectStore, *files.Service) {
	t.Helper()
	h, db := authRouter(t, false)
	store := &testObjectStore{objects: map[string]testObject{}}
	s := files.New(db, store, false)
	RegisterFiles(h.(*gin.Engine), auth.NewService(db), s)
	return h, db, store, s
}

func fileInput(t *testing.T, purpose string) (string, []byte) {
	t.Helper()
	var body bytes.Buffer
	if err := png.Encode(&body, image.NewGray(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(files.Input{Purpose: purpose, Name: "样例.png", ContentType: "image/png", SizeBytes: int64(body.Len())})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw), body.Bytes()
}

func TestFileUploadValidationBindingAndCleanup(t *testing.T) {
	h, db, store, service := mediaRouter(t)
	owner, _ := profileAccountWithHandle(t, h, "file-owner@example.test", "MING")
	other, _ := profileAccountWithHandle(t, h, "file-other@example.test", "OTHER")
	const base = "/api/uploads"
	input, data := fileInput(t, "avatar")
	expectAuthError(t, chatRequest(h, "POST", base, input), 401, "unauthorized")
	for _, body := range []string{
		`{"purpose":"avatar","name":"a","content_type":"application/pdf","size_bytes":10}`,
		`{"purpose":"avatar","name":"a","content_type":"image/png","size_bytes":5242881}`,
		`{"purpose":"trade","name":"a","content_type":"application/pdf","size_bytes":20971521}`,
		`{"purpose":"portfolio","name":"a","content_type":"image/png","size_bytes":0}`,
	} {
		expectAuthError(t, chatRequest(h, "POST", base, body, owner), 400, "invalid_file")
	}
	expectAuthError(t, profileRequest(h, "POST", base, input, owner, "https://other.example"), 403, "cross_origin_denied")
	create := func() files.Upload { return chatJSON[files.Upload](t, chatRequest(h, "POST", base, input, owner), 201) }
	up := create()
	key := "files/" + up.FileID
	complete := base + "/" + up.FileID + "/complete"
	if up.UploadURL == "" || up.ExpiresAt.IsZero() || up.Headers["x-cos-forbid-overwrite"] != "true" {
		t.Fatal(up)
	}
	expectAuthError(t, chatRequest(h, "POST", complete, "{}", other), 404, "file_not_found")
	expectAuthError(t, chatRequest(h, "POST", complete, "{}", owner), 409, "upload_incomplete")
	for _, obj := range []testObject{{body: data[:8], mime: "image/png"}, {body: data, mime: "image/jpeg"}, {body: bytes.Repeat([]byte("x"), len(data)), mime: "image/png"}} {
		store.objects[key] = obj
		expectAuthError(t, chatRequest(h, "POST", complete, "{}", owner), 400, "invalid_file")
	}
	avatarBody := strings.TrimSuffix(firstProfileBody, "}") + fmt.Sprintf(`,"avatar_file_id":%q}`, up.FileID)
	expectAuthError(t, profileRequest(h, "PUT", ownProfilePath, avatarBody, owner, ""), 400, "invalid_request")
	store.objects[key] = testObject{body: data, mime: "image/png"}
	for range 2 {
		f := chatJSON[struct{ File files.File }](t, chatRequest(h, "POST", complete, "{}", owner), 200).File
		if f.FileID != up.FileID || f.SizeBytes != int64(len(data)) || f.Name != "样例.png" {
			t.Fatal(f)
		}
	}
	path := "/api/files/" + up.FileID
	expectAuthError(t, chatRequest(h, "GET", path, "", other), 404, "file_not_found")
	expectAuthError(t, profileRequest(h, "PUT", ownProfilePath, strings.Replace(avatarBody, "MING", "OTHER", 1), other, ""), 400, "invalid_request")
	p := expectProfile(t, profileRequest(h, "PUT", ownProfilePath, avatarBody, owner, ""), 200)
	if p.Avatar != path || p.AvatarFileID == nil || *p.AvatarFileID != up.FileID {
		t.Fatal(p)
	}
	resp := chatRequest(h, "GET", path, "")
	if resp.Code != 200 || !bytes.Equal(resp.Body.Bytes(), data) || resp.Header().Get("Content-Type") != "image/png" {
		t.Fatal(resp.Code)
	}
	if dl := chatRequest(h, "GET", path+"?download=1", ""); dl.Code != 307 || !strings.Contains(dl.Header().Get("Location"), key) {
		t.Fatal(dl.Code)
	}
	expired := create()
	store.objects["files/"+expired.FileID] = testObject{body: data, mime: "image/png"}
	if _, err := db.Exec("UPDATE media_files SET created_at=0"); err != nil {
		t.Fatal(err)
	}
	expectAuthError(t, chatRequest(h, "POST", base+"/"+expired.FileID+"/complete", "{}", owner), 410, "upload_expired")
	store.failDelete = true
	if err := service.Prune(t.Context()); !errors.Is(err, files.ErrUnavailable) {
		t.Fatal(err)
	}
	store.failDelete = false
	if err := service.Prune(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.objects[key]; !ok {
		t.Fatal("deleted active avatar")
	}
	if _, ok := store.objects["files/"+expired.FileID]; ok {
		t.Fatal("orphan remains")
	}
}

func TestPortfolioDownloadAccessFollowsPublishedListing(t *testing.T) {
	h, _, store, _ := mediaRouter(t)
	owner, _ := profileAccount(t, h, "portfolio-owner@example.test")
	other, _ := profileAccount(t, h, "portfolio-viewer@example.test")
	pdf := []byte("%PDF-1.4\n%%EOF\n")
	in := files.Input{Name: "作品.pdf", Purpose: files.Portfolio, ContentType: "application/pdf", SizeBytes: int64(len(pdf))}
	up := chatJSON[files.Upload](t, chatRequest(h, "POST", "/api/uploads", listingJSON(t, in), owner), 201)
	store.objects["files/"+up.FileID] = testObject{body: pdf, mime: in.ContentType}
	f := chatJSON[struct{ File files.File }](t, chatRequest(h, "POST", "/api/uploads/"+up.FileID+"/complete", "", owner), 200).File
	expectAuthError(t, chatRequest(h, "GET", f.URL, ""), 404, "file_not_found")
	input := sampleListingRequest()
	input.AttachmentFileIDs = []string{f.FileID}
	expectAuthError(t, chatRequest(h, "POST", listingPath, listingJSON(t, input), other), 400, "invalid_listing_attachment_file_ids")
	listing := createTestListing(t, h, owner, input)
	if len(listing.Attachments) != 1 || listing.Attachments[0] != f {
		t.Fatal(listing.Attachments)
	}
	link := chatRequest(h, "GET", f.URL, "")
	if link.Code != 307 || link.Header().Get("Location") == "" || link.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatal(link.Code, link.Header())
	}
	expectListing(t, chatRequest(h, "PATCH", listingPath, `{"attachment_file_ids":[]}`, owner), 200)
	expectAuthError(t, chatRequest(h, "GET", f.URL, "", other), 404, "file_not_found")
	if resp := chatRequest(h, "GET", f.URL, "", owner); resp.Code != 307 {
		t.Fatal(resp.Code)
	}
}

func TestGuestFileClaimAndContractAccess(t *testing.T) {
	h, db, store, service := mediaRouter(t)
	buyer, buyerID := profileAccount(t, h, "file-buyer@example.test")
	seller, sellerID := profileAccount(t, h, "file-seller@example.test")
	other, _ := profileAccount(t, h, "file-other@example.test")
	enableTestCalendar(t, h, seller)
	slot := futureWindow()
	slot.EndAt = slot.StartAt.Add(time.Hour)
	expectAvailability(t, profileRequest(h, "POST", availabilityPath, availabilityBody(slot), seller, ""), 201, slot)
	create := callBuyRequest(h, "POST", "", contractBody("图片参考", slot))
	draft := readBuyRequest(t, create, 201)
	guest := create.Result().Cookies()[0]
	second := callBuyRequest(h, "POST", "", "{}", guest)
	another := readBuyRequest(t, second, 201)
	path := fmt.Sprintf("/api/buy-requests/%d", draft.ID)
	otherPath := fmt.Sprintf("/api/buy-requests/%d", another.ID)
	base := path + "/uploads"
	input, data := fileInput(t, "trade")
	expectAuthError(t, chatRequest(h, "POST", base, input, other), 404, "file_not_found")
	up := chatJSON[files.Upload](t, chatRequest(h, "POST", base, input, guest), 201)
	store.objects["files/"+up.FileID] = testObject{body: data, mime: "image/png"}
	finish := "/" + up.FileID + "/complete"
	expectAuthError(t, chatRequest(h, "POST", otherPath+"/uploads"+finish, "{}", guest), 404, "file_not_found")
	f := chatJSON[struct{ File files.File }](t, chatRequest(h, "POST", base+finish, "{}", guest), 200).File
	body := fmt.Sprintf(`{"attachment_file_ids":[%q]}`, f.FileID)
	expectAuthError(t, chatRequest(h, "PATCH", otherPath, body, guest), 400, "buy_request_invalid_attachments")
	got := readBuyRequest(t, chatRequest(h, "PATCH", path, body, guest), 200)
	if len(got.Attachments) != 1 || got.Attachments[0] != f {
		t.Fatal(got)
	}
	for range 8 {
		chatJSON[files.Upload](t, chatRequest(h, "POST", base, input, guest), 201)
	}
	expectAuthError(t, chatRequest(h, "POST", base, input, guest), 429, "upload_limit")
	if resp := chatRequest(h, "GET", f.URL, "", guest); resp.Code != 200 || !bytes.Equal(resp.Body.Bytes(), data) {
		t.Fatal(resp.Code)
	}
	expectAuthError(t, chatRequest(h, "GET", f.URL, "", buyer), 404, "file_not_found")
	readBuyRequest(t, chatRequest(h, "POST", path+"/publish", "{}", buyer, guest), 200)
	var owner int64
	if err := db.QueryRow("SELECT owner_id FROM media_files WHERE id=? AND draft_id IS NULL", f.FileID).Scan(&owner); err != nil || owner != buyerID {
		t.Fatal(owner, err)
	}
	expectAuthError(t, chatRequest(h, "GET", f.URL, "", guest), 404, "file_not_found")
	expectAuthError(t, chatRequest(h, "GET", f.URL, "", seller), 404, "file_not_found")
	payload := fmt.Sprintf(`{"buy_request_id":%d,"seller_id":%d,"start_at":%q,"end_at":%q,"price_cents":20000,"title":"图片参考"}`, draft.ID, sellerID, slot.StartAt.Format(time.RFC3339), slot.EndAt.Format(time.RFC3339))
	response := chatRequest(h, "POST", bookingsPath, payload, buyer)
	expectHTTPBooking(t, response, 201, booking.Negotiating)
	detail := chatJSON[struct{ Booking booking.Detail }](t, response, 201).Booking
	attachments := detail.Contract.Versions[0].Terms.Attachments
	if len(attachments) != 1 || attachments[0] != f {
		t.Fatal(attachments)
	}
	if resp := chatRequest(h, "GET", f.URL, "", seller); resp.Code != 200 {
		t.Fatal(resp.Code)
	}
	expectAuthError(t, chatRequest(h, "GET", f.URL, "", other), 404, "file_not_found")
	if _, err := db.Exec("UPDATE media_files SET created_at=0"); err != nil {
		t.Fatal(err)
	}
	if err := service.Prune(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.objects["files/"+up.FileID]; !ok {
		t.Fatal("contract file was pruned")
	}
}
