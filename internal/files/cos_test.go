package files

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"testing"
)

func TestSignedUploadBindsSizeTypeHostAndOverwriteProtection(t *testing.T) {
	c, err := NewCOS("unit-1230000000", "ap-shanghai", "test-id", "test-key", "test-token")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := c.SignPut(context.Background(), "files/example", Input{ContentType: "image/png", SizeBytes: 382})
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if u.Host != "unit-1230000000.cos.ap-shanghai.myqcloud.com" || u.Path != "/files/example" || q.Get("x-cos-security-token") != "test-token" {
		t.Fatal("incorrect upload target or session credential")
	}
	headers := strings.Split(q.Get("q-header-list"), ";")
	for _, key := range []string{"content-length", "content-type", "host", "x-cos-forbid-overwrite"} {
		if !slices.Contains(headers, key) {
			t.Errorf("missing signed header %s", key)
		}
	}
}
